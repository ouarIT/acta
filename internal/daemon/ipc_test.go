// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package daemon

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/pipewire"
)

func shortRuntimeDir(t *testing.T) string {
	t.Helper()
	// Keep UNIX socket path comfortably below Linux's 108-byte sun_path limit.
	dir, err := os.MkdirTemp("", "acta-ipc-*")
	if err != nil {
		t.Fatalf("create short runtime dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	return dir
}

func TestIPC_FullControlLifecycleAndValidation(t *testing.T) {
	shortRuntimeDir(t)

	h := newTestDaemon(t)
	h.monitor.setCurrent(pipewire.Snapshot{
		DefaultSink:   "alsa_output.test",
		DefaultSource: "alsa_input.test",
		SourceMuted:   true,
	})
	h.queue.inProgress = "session-1.opus"
	h.queue.pending = 2

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := h.daemon.startIPCServer(ctx); err != nil {
		t.Fatalf("startIPCServer failed: %v", err)
	}

	// 1. status while watching
	resp, err := SendIPC(IPCRequest{Action: "status"})
	if err != nil {
		t.Fatalf("SendIPC(status) failed: %v", err)
	}
	if !resp.OK || resp.Status == nil || resp.Status.State != StateWatching ||
		resp.Status.DefaultSink != "alsa_output.test" || !resp.Status.SourceMuted ||
		resp.Status.ProcessingJob != "session-1.opus" || resp.Status.QueuedJobs != 2 {
		t.Fatalf("unexpected initial status response: %+v", resp)
	}

	// 2. Start an active recording and verify invalid pause duration (B5 regression) does NOT discard it.
	active := pipewire.Snapshot{CallActive: true, ActiveApp: "firefox", DefaultSink: "alsa_output.test", DefaultSource: "alsa_input.test"}
	h.daemon.handleTick(active)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(active)
	sess := h.sessions[0]

	for _, badDur := range []string{"30mins", "-5m", "0s", "abc"} {
		r, err := SendIPC(IPCRequest{Action: "pause", Duration: badDur})
		if err != nil {
			t.Fatalf("SendIPC(pause %q) transport error: %v", badDur, err)
		}
		if r.OK {
			t.Fatalf("invalid duration %q must return OK=false, got: %+v", badDur, r)
		}
		if h.daemon.state != StateRecording || sess.discarded {
			t.Fatalf("invalid pause %q must NOT discard active recording or change state; state=%s discarded=%v",
				badDur, h.daemon.state, sess.discarded)
		}
	}

	// 3. status during recording includes live Telemetry
	recStatus, err := SendIPC(IPCRequest{Action: "status"})
	if err != nil || !recStatus.OK || recStatus.Status.Telemetry == nil || recStatus.Status.ActiveApp != "firefox" {
		t.Fatalf("expected live telemetry & activeApp during recording, got: %+v (err=%v)", recStatus, err)
	}

	// 4. Valid timed pause discards active recording, clears ActiveApp (B5), and expires at exact boundary.
	pauseResp, err := SendIPC(IPCRequest{Action: "pause", Duration: "15m"})
	if err != nil || !pauseResp.OK {
		t.Fatalf("valid timed pause failed: %+v (err=%v)", pauseResp, err)
	}
	if !sess.discarded {
		t.Fatal("expected active session discarded on manual pause")
	}
	pausedStatus, err := SendIPC(IPCRequest{Action: "status"})
	if err != nil || pausedStatus.Status.State != StatePausedManual ||
		pausedStatus.Status.ActiveApp != "" || pausedStatus.Status.PausedUntil == nil {
		t.Fatalf("unexpected paused status (B5 check): %+v (err=%v)", pausedStatus, err)
	}

	// 5. stop while manually paused must NOT clear manual pause!
	stopWhilePaused, err := SendIPC(IPCRequest{Action: "stop"})
	if err != nil || !stopWhilePaused.OK {
		t.Fatalf("stop failed: %+v (err=%v)", stopWhilePaused, err)
	}
	if h.daemon.state != StatePausedManual {
		t.Fatalf("stop while paused_manual must keep paused_manual, got %s", h.daemon.state)
	}

	// 6. Pause stays active at 14m59.999999999s, expires at exact 15m0s.
	h.clock.Advance(15*time.Minute - time.Nanosecond)
	h.daemon.handleTick(active)
	if h.daemon.state != StatePausedManual {
		t.Fatalf("pause must remain active 1ns before expiry, got %s", h.daemon.state)
	}
	h.clock.Advance(time.Nanosecond)
	h.daemon.handleTick(active)
	if h.daemon.state != StateWatching {
		t.Fatalf("pause must expire at exact deadline -> watching, got %s", h.daemon.state)
	}

	// 7. Indefinite pause + explicit resume
	indef, err := SendIPC(IPCRequest{Action: "pause"})
	if err != nil || !indef.OK || !strings.Contains(indef.Message, "indefinitely") {
		t.Fatalf("indefinite pause unexpected response: %+v (err=%v)", indef, err)
	}
	resumed, err := SendIPC(IPCRequest{Action: "resume"})
	if err != nil || !resumed.OK || h.daemon.state != StateWatching {
		t.Fatalf("resume failed: %+v state=%s err=%v", resumed, h.daemon.state, err)
	}

	// 8. Unknown action returns OK=false
	unk, err := SendIPC(IPCRequest{Action: "self-destruct"})
	if err != nil || unk.OK || !strings.Contains(unk.Message, "unknown action") {
		t.Fatalf("expected OK=false for unknown action, got %+v (err=%v)", unk, err)
	}

	// 9. Context cancellation cleans up UNIX socket file
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(config.SocketPath()); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected UNIX socket %s to be removed after context cancellation", config.SocketPath())
}

func TestIPC_ConcurrentClientsAndMalformedClientResilience(t *testing.T) {
	shortRuntimeDir(t)

	h := newTestDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := h.daemon.startIPCServer(ctx); err != nil {
		t.Fatalf("startIPCServer: %v", err)
	}

	// Send malformed truncated JSON directly over raw UNIX socket; server must not crash or hang.
	rawConn, err := net.DialTimeout("unix", config.SocketPath(), time.Second)
	if err != nil {
		t.Fatalf("dial raw unix socket: %v", err)
	}
	_, _ = rawConn.Write([]byte(`{"action":`))
	_ = rawConn.Close()

	// Hammer the daemon concurrently with IPC calls and PipeWire ticks under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				action := "status"
				switch (id + j) % 4 {
				case 1:
					action = "pause"
				case 2:
					action = "resume"
				case 3:
					action = "stop"
				}
				resp, err := SendIPC(IPCRequest{Action: action})
				if err != nil {
					t.Errorf("concurrent SendIPC(%s) failed: %v", action, err)
					return
				}
				if !resp.OK {
					t.Errorf("concurrent SendIPC(%s) returned OK=false: %+v", action, resp)
					return
				}
			}
		}(i)
	}

	// Concurrent PipeWire ticks
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			h.daemon.handleTick(pipewire.Snapshot{CallActive: i%2 == 0, ActiveApp: "firefox"})
		}
	}()

	wg.Wait()
}

func TestIPC_SendIPCWhenDaemonNotRunningReturnsClearError(t *testing.T) {
	shortRuntimeDir(t)

	_, err := SendIPC(IPCRequest{Action: "status"})
	if err == nil || !strings.Contains(err.Error(), "does not appear to be running") {
		t.Fatalf("expected clear daemon-not-running error, got: %v", err)
	}
}
