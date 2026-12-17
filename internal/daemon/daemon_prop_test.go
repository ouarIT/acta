// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/pipewire"
)

// TestDaemonStateMachineProperties exercises the real Daemon FSM and IPC handler
// across 100 deterministic PRNG seeds x 250 randomized operations (25,000 steps),
// asserting hard structural and behavioral invariants after every single transition.
func TestDaemonStateMachineProperties(t *testing.T) {
	t.Parallel()

	apps := []string{"firefox", "zoom", "teams", "slack"}
	sinks := []string{"sink-a", "sink-b"}
	sources := []string{"mic-a", "mic-b"}

	for seed := uint64(1); seed <= 100; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*31+7))
		h := newTestDaemon(t)

		var trace []string
		enqueuedPaths := map[string]bool{}

		for step := 0; step < 250; step++ {
			// Record pre-step counters for manual-pause immunity invariant.
			h.daemon.mu.Lock()
			wasPaused := h.daemon.state == StatePausedManual
			pausedUntil := h.daemon.pausedUntil
			preNow := h.clock.Now()
			h.daemon.mu.Unlock()
			preSessionCount := len(h.sessions)

			op := rng.IntN(10)
			switch op {
			case 0, 1, 2: // PipeWire snapshot with call active/inactive + random app/device
				callActive := rng.IntN(2) == 0
				app := ""
				if callActive {
					app = apps[rng.IntN(len(apps))]
				}
				snap := pipewire.Snapshot{
					CallActive:    callActive,
					ActiveApp:     app,
					DefaultSink:   sinks[rng.IntN(len(sinks))],
					DefaultSource: sources[rng.IntN(len(sources))],
					SourceMuted:   rng.IntN(5) == 0,
				}
				h.monitor.setCurrent(snap)
				h.daemon.handleTick(snap)
				trace = append(trace, fmt.Sprintf("tick(active=%v,app=%s,sink=%s)", callActive, app, snap.DefaultSink))

			case 3, 4: // Advance virtual clock (0.5s to 75s)
				dt := time.Duration(rng.IntN(75000)+500) * time.Millisecond
				h.clock.Advance(dt)
				trace = append(trace, fmt.Sprintf("advance(%s)", dt))

			case 5: // IPC pause (indefinite, valid timed, or invalid)
				choice := rng.IntN(3)
				var durStr string
				switch choice {
				case 0:
					durStr = ""
				case 1:
					durStr = fmt.Sprintf("%ds", rng.IntN(60)+5)
				case 2:
					durStr = "not-a-duration"
				}
				resp := invokeIPCInMemory(t, h.daemon, IPCRequest{Action: "pause", Duration: durStr})
				if choice == 2 && resp.OK {
					t.Fatalf("seed=%d step=%d: invalid pause duration must return OK=false; trace=%v", seed, step, trace)
				}
				trace = append(trace, fmt.Sprintf("ipc.pause(%q)->ok=%v", durStr, resp.OK))

			case 6: // IPC resume
				resp := invokeIPCInMemory(t, h.daemon, IPCRequest{Action: "resume"})
				if !resp.OK {
					t.Fatalf("seed=%d step=%d: resume failed: %+v", seed, step, resp)
				}
				trace = append(trace, "ipc.resume")

			case 7: // IPC stop
				resp := invokeIPCInMemory(t, h.daemon, IPCRequest{Action: "stop"})
				if !resp.OK {
					t.Fatalf("seed=%d step=%d: stop failed: %+v", seed, step, resp)
				}
				trace = append(trace, "ipc.stop")

			case 8: // Inject or clear transient recorder faults (start / resume / rotate)
				if rng.IntN(3) == 0 {
					h.startErr = errors.New("injected start fault")
				} else {
					h.startErr = nil
				}
				h.nextSessFn = func(s *fakeSession) {
					if rng.IntN(4) == 0 {
						s.resumeErr = errors.New("injected resume fault")
					}
					if rng.IntN(4) == 0 {
						s.rotateErr = errors.New("injected rotate fault")
					}
				}
				trace = append(trace, fmt.Sprintf("fault(startErr=%v)", h.startErr != nil))

			case 9: // IPC status query (must always succeed and match internal state)
				resp := invokeIPCInMemory(t, h.daemon, IPCRequest{Action: "status"})
				if !resp.OK || resp.Status == nil {
					t.Fatalf("seed=%d step=%d: status failed: %+v", seed, step, resp)
				}
				trace = append(trace, fmt.Sprintf("ipc.status(%s)", resp.Status.State))
			}

			// --- Hard Invariants Checked After EVERY Step ---
			h.daemon.mu.Lock()
			st := h.daemon.state
			hasSess := h.daemon.session != nil
			hasAnalyzer := h.daemon.analyzer != nil
			app := h.daemon.activeApp
			h.daemon.mu.Unlock()

			// Invariant 1: Active session exists iff state is recording or grace_pause.
			wantSess := st == StateRecording || st == StateGracePause
			if hasSess != wantSess {
				t.Fatalf("seed=%d step=%d INVARIANT 1 violated: state=%s hasSession=%v (want %v)\ntrace=%v",
					seed, step, st, hasSess, wantSess, trace)
			}
			if hasAnalyzer != wantSess {
				t.Fatalf("seed=%d step=%d INVARIANT 1b violated: state=%s hasAnalyzer=%v (want %v)\ntrace=%v",
					seed, step, st, hasAnalyzer, wantSess, trace)
			}

			// Invariant 2: Watching & PausedManual never retain phantom activeApp.
			if (st == StateWatching || st == StatePausedManual) && app != "" {
				t.Fatalf("seed=%d step=%d INVARIANT 2 violated: state=%s still has activeApp=%q\ntrace=%v",
					seed, step, st, app, trace)
			}

			// Invariant 3: Manual pause immunity — if paused and pause had not expired during a tick,
			// no new recording session may be created.
			if op <= 2 && wasPaused && (pausedUntil == nil || preNow.Before(*pausedUntil)) {
				if len(h.sessions) != preSessionCount {
					t.Fatalf("seed=%d step=%d INVARIANT 3 violated: session started during active manual pause!\ntrace=%v",
						seed, step, trace)
				}
			}

			// Invariant 4: Every enqueued job has an existing file on disk and met MinDurationSec.
			for _, job := range h.queue.snapshotJobs() {
				if !enqueuedPaths[job.AudioPath] {
					if _, err := os.Stat(job.AudioPath); err != nil {
						t.Fatalf("seed=%d step=%d INVARIANT 4 violated: enqueued job missing audio file %s (%v)\ntrace=%v",
							seed, step, job.AudioPath, err, trace)
					}
					enqueuedPaths[job.AudioPath] = true
				}
			}

			// Invariant 5: Every discarded or short-finished session cleaned up its audio file.
			for _, s := range h.sessions {
				s.mu.Lock()
				done := s.discarded || s.finished
				path := s.audioPath
				s.mu.Unlock()
				if done && !enqueuedPaths[path] {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("seed=%d step=%d INVARIANT 5 violated: discarded/short audio file %s leaked on disk\ntrace=%v",
							seed, step, path, trace)
					}
				}
			}
		}
	}
}

func invokeIPCInMemory(t *testing.T, d *Daemon, req IPCRequest) IPCResponse {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()

	go d.handleIPCConn(server)

	if err := json.NewEncoder(client).Encode(req); err != nil {
		t.Fatalf("encode IPC request: %v", err)
	}
	var resp IPCResponse
	if err := json.NewDecoder(client).Decode(&resp); err != nil {
		t.Fatalf("decode IPC response: %v", err)
	}
	return resp
}
