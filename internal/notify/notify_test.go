// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package notify

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type dispatchedCall struct {
	path string
	args []string
}

func TestNotifier_DisabledNeverProbesOrDispatches(t *testing.T) {
	t.Parallel()

	n := New(false)
	var lookCalls, runCalls int
	n.lookPath = func(string) (string, error) {
		lookCalls++
		return "/usr/bin/notify-send", nil
	}
	n.runner = func(string, ...string) error {
		runCalls++
		return nil
	}

	n.Info("k1", "Title", "Body", 10*time.Second)
	n.Warn("k2", "Warn", "Details", 10*time.Second)
	n.Done("Done", "Saved")
	n.Send("k3", "low", "", "Raw", "Msg", 5*time.Second)

	if lookCalls != 0 || runCalls != 0 {
		t.Fatalf("disabled notifier invoked OS seams: lookCalls=%d runCalls=%d", lookCalls, runCalls)
	}
	if len(n.lastSent) != 0 {
		t.Fatalf("disabled notifier mutated lastSent: %+v", n.lastSent)
	}
}

func TestNotifier_CooldownExactBoundaryAndKeyIsolation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	n := New(true)
	n.now = func() time.Time { return now }
	n.lookPath = func(file string) (string, error) { return "/bin/" + file, nil }

	var calls []dispatchedCall
	n.runner = func(path string, args ...string) error {
		calls = append(calls, dispatchedCall{path: path, args: append([]string(nil), args...)})
		return nil
	}

	// t = 0: first dispatch for "mic" fires
	n.Warn("mic", "No mic", "Check mute", 60*time.Second)
	if len(calls) != 1 {
		t.Fatalf("t=0: expected 1 dispatch, got %d", len(calls))
	}

	// t = 59.999999999s (1ns before cooldown expiry): "mic" MUST be suppressed
	now = now.Add(60*time.Second - time.Nanosecond)
	n.Warn("mic", "No mic", "Duplicate", 60*time.Second)
	if len(calls) != 1 {
		t.Fatalf("t=cooldown-1ns: expected duplicate suppressed (calls=1), got %d", len(calls))
	}

	// Different key at t < 60s MUST NOT be blocked by "mic"
	n.Warn("remote", "No remote", "Silent", 60*time.Second)
	if len(calls) != 2 {
		t.Fatalf("distinct key 'remote' should dispatch (calls=2), got %d", len(calls))
	}

	// t = 60.000s (exact cooldown boundary): "mic" MUST fire again (kills `<` -> `<=` mutant M6)
	now = now.Add(time.Nanosecond)
	n.Warn("mic", "No mic", "Second alert", 60*time.Second)
	if len(calls) != 3 {
		t.Fatalf("t=cooldown: expected dispatch at exact boundary (calls=3), got %d", len(calls))
	}

	// Empty key (Done) and zero/negative cooldown must NEVER throttle even at identical timestamps
	n.Done("Ready 1", "Folder 1")
	n.Done("Ready 2", "Folder 2")
	n.Send("mic", "normal", "", "Immediate", "No cooldown", 0)
	if len(calls) != 6 {
		t.Fatalf("empty key / zero cooldown should never throttle (calls=6), got %d", len(calls))
	}
}

func TestNotifier_ArgvConstructionAndLeadingDashPayloadSafety(t *testing.T) {
	t.Parallel()

	n := New(true)
	n.lookPath = func(file string) (string, error) { return "/usr/bin/" + file, nil }

	var calls []dispatchedCall
	n.runner = func(path string, args ...string) error {
		calls = append(calls, dispatchedCall{path: path, args: append([]string(nil), args...)})
		return nil
	}

	n.Info("", "Acta active", "Monitoring calls", 0)
	n.Warn("", "Mic muted", "Check switch", 0)
	n.Done("Minutes ready", "/tmp/out")
	n.Send("", "low", "", "--urgency=critical", "-h malicious flag", 0)

	want := [][]string{
		{"--app-name=Acta", "--urgency=normal", "--icon=audio-input-microphone", "--", "Acta active", "Monitoring calls"},
		{"--app-name=Acta", "--urgency=critical", "--icon=dialog-warning", "--", "Mic muted", "Check switch"},
		{"--app-name=Acta", "--urgency=normal", "--icon=document-save", "--", "Minutes ready", "/tmp/out"},
		{"--app-name=Acta", "--urgency=low", "--", "--urgency=critical", "-h malicious flag"},
	}

	if len(calls) != len(want) {
		t.Fatalf("got %d calls, want %d", len(calls), len(want))
	}
	for i := range want {
		if calls[i].path != "/usr/bin/notify-send" {
			t.Errorf("call[%d].path = %q, want /usr/bin/notify-send", i, calls[i].path)
		}
		if !reflect.DeepEqual(calls[i].args, want[i]) {
			t.Errorf("call[%d].args =\n  got:  %#v\n  want: %#v", i, calls[i].args, want[i])
		}
	}
}

func TestNotifier_MissingBinaryDegradesGracefully(t *testing.T) {
	t.Parallel()

	n := New(true)
	n.lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	var called bool
	n.runner = func(string, ...string) error {
		called = true
		return nil
	}

	n.Info("missing-bin", "Title", "Body", time.Second)
	if called {
		t.Fatal("runner must not be called when notify-send is not found in PATH")
	}
}

func TestNotifier_ConcurrentSameKeyCooldownAtomicUnderRace(t *testing.T) {
	t.Parallel()

	n := New(true)
	n.lookPath = func(string) (string, error) { return "/usr/bin/notify-send", nil }
	var dispatches atomic.Int32
	n.runner = func(string, ...string) error {
		dispatches.Add(1)
		return nil
	}

	const goroutines = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			<-start
			n.Warn("storm-key", "Alert", "Body", 30*time.Second)
		}()
	}
	close(start)
	wg.Wait()

	if got := dispatches.Load(); got != 1 {
		t.Fatalf("concurrent calls on identical key dispatched %d times, want exactly 1", got)
	}
}

func TestNotifier_DefaultRunnerExecutesAndReapsRealSubprocess(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "invocations.log")
	fakeBin := filepath.Join(tmpDir, "notify-send")

	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\n", logFile)
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake notify-send: %v", err)
	}

	t.Setenv("PATH", tmpDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	n := New(true)
	n.Info("real-exec", "Recording", "--body-with-dash", 0)

	deadline := time.Now().Add(3 * time.Second)
	var content string
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(logFile)
		if err == nil && strings.Contains(string(data), "--body-with-dash") {
			content = string(data)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(content, "--app-name=Acta --urgency=normal --icon=audio-input-microphone -- Recording --body-with-dash") {
		t.Fatalf("fake notify-send did not receive expected argv; log=%q", content)
	}

	// Verify runner error does not panic when executable fails to start.
	if err := defaultRunner(filepath.Join(tmpDir, "nonexistent-binary"), "--help"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist from defaultRunner on missing path, got: %v", err)
	}
}
