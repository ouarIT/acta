// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>
//go:build integration

package pipewire

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireLiveBinary(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("live integration test requires %q in PATH: %v", name, err)
	}
	return path
}

// TestLivePipeWire_PwDumpSnapshotContract parses the real one-shot `pw-dump`
// output with the production decoder and verifies that the live schema still
// yields tracked nodes, media.class props, and default-device metadata.
func TestLivePipeWire_PwDumpSnapshotContract(t *testing.T) {
	pwDump := requireLiveBinary(t, "pw-dump")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, pwDump).CombinedOutput()
	if err != nil {
		if ctx.Err() == nil && !strings.Contains(string(out), "Failed to connect") {
			t.Fatalf("real pw-dump failed: %v\n%s", err, out)
		}
		t.Skipf("no live PipeWire session available for pw-dump contract test: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	// Generic UI check: confirm the raw output actually carries the metadata key
	// we rely on, so the test can fail if monitor silently falls back due to drift.
	var rawObjects []map[string]interface{}
	if err := json.Unmarshal(out, &rawObjects); err != nil {
		t.Fatalf("real pw-dump output is not valid JSON: %v", err)
	}
	rawHasDefaultSink := false
	for _, obj := range rawObjects {
		entries, _ := obj["metadata"].([]interface{})
		for _, entry := range entries {
			m, _ := entry.(map[string]interface{})
			if m["key"] == "default.audio.sink" {
				rawHasDefaultSink = true
			}
		}
	}

	m := NewMonitor([]string{"firefox", "chromium"})
	m.resolvePulse = func() (string, string) { return "__fallback_mic__", "__fallback_sink__.monitor" }
	m.probeMuted = func() bool { return false }

	var snaps []Snapshot
	err = m.consumeStream(bytes.NewReader(out), func(s Snapshot) {
		snaps = append(snaps, s)
	})
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("expected EOF after parsing real one-shot pw-dump, got: %v", err)
	}
	if len(snaps) == 0 {
		t.Fatal("production parser emitted no snapshots for real pw-dump output")
	}
	snap := snaps[len(snaps)-1]
	if snap.DefaultSink == "" || snap.DefaultSource == "" || snap.UpdatedAt.IsZero() {
		t.Fatalf("real pw-dump produced incomplete snapshot: %+v", snap)
	}
	if rawHasDefaultSink && snap.DefaultSink == "__fallback_sink__.monitor" {
		t.Fatalf("real pw-dump metadata contains default.audio.sink but production parser fell back; metadata schema may have changed: %+v", snap)
	}

	m.mu.RLock()
	trackedNodes := len(m.nodes)
	hasMediaClass := false
	for _, n := range m.nodes {
		if n.MediaClass != "" {
			hasMediaClass = true
			break
		}
	}
	m.mu.RUnlock()
	if trackedNodes == 0 || !hasMediaClass {
		t.Fatalf("production parser did not track real PipeWire nodes/media.class (nodes=%d hasMediaClass=%v); pw-dump schema may have changed", trackedNodes, hasMediaClass)
	}
}

// TestLivePipeWire_RealtimeCallLifecycle drives a real `pw-dump -m` stream and
// creates real PipeWire-Pulse input/output streams (paplay + parec) to verify
// call detection activates and clears from genuine incremental events.
func TestLivePipeWire_RealtimeCallLifecycle(t *testing.T) {
	pwDump := requireLiveBinary(t, "pw-dump")
	pactl := requireLiveBinary(t, "pactl")
	paplay := requireLiveBinary(t, "paplay")
	parec := requireLiveBinary(t, "parec")

	if out, err := exec.Command(pactl, "info").CombinedOutput(); err != nil {
		t.Skipf("no live PipeWire-Pulse server available for realtime PipeWire test: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command(pwDump).CombinedOutput(); err != nil {
		t.Skipf("no live PipeWire session available for realtime test: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	dir := t.TempDir()
	wavPath := filepath.Join(dir, "silence.wav")
	writeSilentWAV(t, wavPath, 3.0)

	// Give both real Pulse streams the same application identity so the
	// production same-app gate is exercised with paplay + parec.
	const liveApp = "acta-live-probe"
	pulseEnv := append(os.Environ(),
		"PULSE_PROP=application.name="+liveApp+" application.process.binary="+liveApp)
	m := NewMonitor([]string{liveApp})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	snaps := make(chan Snapshot, 256)
	runDone := make(chan error, 1)
	go func() {
		runDone <- m.Run(ctx, func(s Snapshot) {
			select {
			case snaps <- s:
			case <-ctx.Done():
			}
		})
	}()

	if _, ok := waitForSnapshot(t, snaps, 5*time.Second, func(s Snapshot) bool {
		return !s.UpdatedAt.IsZero()
	}); !ok {
		t.Fatal("timed out waiting for initial snapshot from real pw-dump -m")
	}

	playCtx, playCancel := context.WithCancel(ctx)
	defer playCancel()
	play := exec.CommandContext(playCtx, paplay, wavPath)
	play.Env = pulseEnv
	var playErr bytes.Buffer
	play.Stderr = &playErr
	if err := play.Start(); err != nil {
		t.Fatalf("start real paplay stream: %v", err)
	}
	recCtx, recCancel := context.WithCancel(ctx)
	defer recCancel()
	rec := exec.CommandContext(recCtx, parec,
		"--device=@DEFAULT_MONITOR@", "--rate=16000", "--channels=1", "--format=s16le")
	rec.Env = pulseEnv
	rec.Stdout = io.Discard
	var recErr bytes.Buffer
	rec.Stderr = &recErr
	if err := rec.Start(); err != nil {
		playCancel()
		_ = play.Wait()
		t.Fatalf("start real parec stream: %v", err)
	}

	if _, ok := waitForSnapshot(t, snaps, 6*time.Second, func(s Snapshot) bool {
		return s.CallActive && s.HasMicStream && s.HasOutStream
	}); !ok {
		playCancel()
		recCancel()
		_ = play.Wait()
		_ = rec.Wait()
		t.Fatalf("real PipeWire streams did not trigger CallActive via production Monitor; paplay stderr=%q parec stderr=%q",
			playErr.String(), recErr.String())
	}

	playCancel()
	recCancel()
	_ = play.Wait()
	_ = rec.Wait()

	if _, ok := waitForSnapshot(t, snaps, 6*time.Second, func(s Snapshot) bool {
		return !s.CallActive && !s.HasMicStream && !s.HasOutStream && s.ActiveApp == ""
	}); !ok {
		t.Fatal("real PipeWire stream removal did not clear CallActive via production Monitor")
	}

	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled when stopping real Monitor.Run, got: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("real Monitor.Run did not exit after context cancellation")
	}
}

func waitForSnapshot(t *testing.T, ch <-chan Snapshot, timeout time.Duration, pred func(Snapshot) bool) (Snapshot, bool) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case s := <-ch:
			if pred(s) {
				return s, true
			}
		case <-timer.C:
			return Snapshot{}, false
		}
	}
}

func writeSilentWAV(t *testing.T, path string, seconds float64) {
	t.Helper()
	const sampleRate = 48000
	frames := int(float64(sampleRate) * seconds)
	const channels = 2
	dataSize := frames * channels * 2
	buf := make([]byte, 44+dataSize)

	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], channels)
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*channels*2)
	binary.LittleEndian.PutUint16(buf[32:34], channels*2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	// PCM payload is already all zeroes (silence).
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatalf("write silent WAV fixture: %v", err)
	}
}

// TestLivePipeWire_PactlDefaultsContract verifies production parsing of the
// installed `pactl info` output.
func TestLivePipeWire_PactlDefaultsContract(t *testing.T) {
	pactl := requireLiveBinary(t, "pactl")
	out, err := exec.Command(pactl, "info").CombinedOutput()
	if err != nil {
		t.Skipf("no live PipeWire-Pulse server available for pactl contract test: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	gotMic, gotSink := ResolvePulseDefaults()
	wantMic, wantSink := parsePactlInfo(string(out))
	if gotMic != wantMic || gotSink != wantSink {
		t.Fatalf("ResolvePulseDefaults() = (%q, %q), parsePactlInfo(real output) = (%q, %q)", gotMic, gotSink, wantMic, wantSink)
	}
	if gotMic == "" || gotSink == "" || !strings.HasSuffix(gotSink, ".monitor") {
		t.Fatalf("unexpected pactl default devices parsed from real output: mic=%q sinkMonitor=%q", gotMic, gotSink)
	}
	if gotMic == "default" && strings.Contains(string(out), "Default Source:") {
		t.Fatalf("parser fell back to default despite real pactl output containing Default Source:\n%s", out)
	}
}
