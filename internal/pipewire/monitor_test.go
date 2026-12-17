// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipewire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newTestMonitor(allowed []string) *Monitor {
	m := NewMonitor(allowed)
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return base }
	m.resolvePulse = func() (string, string) { return "fallback_mic", "fallback_sink.monitor" }
	m.probeMuted = func() bool { return false }
	return m
}

func TestEvaluate_CallDetectionTruthTable(t *testing.T) {
	t.Parallel()

	defaultApps := []string{
		"firefox", "chromium", "google-chrome", "chrome", "brave",
		"msedge", "vivaldi", "zen", "opera", "teams", "teams-for-linux",
		"zoom", "slack", "meet",
	}

	tests := []struct {
		name           string
		nodes          map[int]nodeRecord
		wantCallActive bool
		wantApp        string
		wantHasMic     bool
		wantHasOut     bool
	}{
		{
			name:           "empty graph has no active call",
			nodes:          map[int]nodeRecord{},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     false,
		},
		{
			name: "passive browser video playback without mic does not trigger call",
			nodes: map[int]nodeRecord{
				10: {ID: 10, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Firefox", Binary: "firefox"},
			},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     true,
		},
		{
			name: "passive music player without mic does not trigger call",
			nodes: map[int]nodeRecord{
				11: {ID: 11, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Spotify", Binary: "spotify"},
			},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     false,
		},
		{
			name: "active browser WebRTC call with running mic and output triggers call",
			nodes: map[int]nodeRecord{
				20: {ID: 20, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "firefox"},
				21: {ID: 21, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Firefox", Binary: "firefox"},
			},
			wantCallActive: true,
			wantApp:        "firefox",
			wantHasMic:     true,
			wantHasOut:     true,
		},
		{
			name: "allowed mic with unrelated running app output does NOT trigger call (Firefox false-positive regression)",
			nodes: map[int]nodeRecord{
				22: {ID: 22, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "firefox"},
				23: {ID: 23, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Spotify", Binary: "spotify"},
			},
			wantCallActive: false,
			wantApp:        "firefox",
			wantHasMic:     true,
			wantHasOut:     false,
		},
		{
			name: "allowed mic with non-allowed filter-chain output does NOT trigger call",
			nodes: map[int]nodeRecord{
				24: {ID: 24, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Zoom", Binary: "zoom"},
				25: {ID: 25, State: "running", MediaClass: "Stream/Output/Audio", AppName: "EasyEffects", Binary: "easyeffects"},
			},
			wantCallActive: false,
			wantApp:        "zoom",
			wantHasMic:     true,
			wantHasOut:     false,
		},
		{
			name: "allowed mic from one app with allowed output from another app does NOT trigger call",
			nodes: map[int]nodeRecord{
				26: {ID: 26, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "firefox"},
				27: {ID: 27, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Zoom", Binary: "zoom"},
			},
			wantCallActive: false,
			wantApp:        "firefox",
			wantHasMic:     true,
			wantHasOut:     true,
		},
		{
			name: "same app streams matching different allowed aliases still trigger call",
			nodes: map[int]nodeRecord{
				28: {ID: 28, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Chrome", Binary: "chrome"},
				29: {ID: 29, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Google Chrome"},
			},
			wantCallActive: true,
			wantApp:        "chrome",
			wantHasMic:     true,
			wantHasOut:     true,
		},
		{
			name: "allowed mic alone with only stale suspended output must NOT trigger call (B2 regression)",
			nodes: map[int]nodeRecord{
				30: {ID: 30, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "firefox"},
				31: {ID: 31, State: "suspended", MediaClass: "Stream/Output/Audio", AppName: "Firefox", Binary: "firefox"},
			},
			wantCallActive: false,
			wantApp:        "firefox",
			wantHasMic:     true,
			wantHasOut:     false,
		},
		{
			name: "allowed mic alone with only idle output must NOT trigger call (B2 regression)",
			nodes: map[int]nodeRecord{
				32: {ID: 32, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Chromium", Binary: "chromium"},
				33: {ID: 33, State: "idle", MediaClass: "Stream/Output/Audio", AppName: "Chromium", Binary: "chromium"},
			},
			wantCallActive: false,
			wantApp:        "chromium",
			wantHasMic:     true,
			wantHasOut:     false,
		},
		{
			name: "non-allowed app recording mic while browser plays music does NOT trigger call",
			nodes: map[int]nodeRecord{
				40: {ID: 40, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Audacity", Binary: "audacity"},
				41: {ID: 41, State: "running", MediaClass: "Stream/Output/Audio", AppName: "Firefox", Binary: "firefox"},
			},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     true,
		},
		{
			name: "suspended browser mic and output do NOT trigger call",
			nodes: map[int]nodeRecord{
				42: {ID: 42, State: "suspended", MediaClass: "Stream/Input/Audio", AppName: "Slack", Binary: "slack"},
				43: {ID: 43, State: "suspended", MediaClass: "Stream/Output/Audio", AppName: "Slack", Binary: "slack"},
			},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     false,
		},
		{
			name: "non-audio video/sink nodes are ignored",
			nodes: map[int]nodeRecord{
				44: {ID: 44, State: "running", MediaClass: "Audio/Sink", AppName: "firefox", Binary: "firefox"},
				45: {ID: 45, State: "running", MediaClass: "Stream/Input/Video", AppName: "firefox", Binary: "firefox"},
			},
			wantCallActive: false,
			wantApp:        "",
			wantHasMic:     false,
			wantHasOut:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestMonitor(defaultApps)
			m.nodes = tc.nodes
			snap := m.Evaluate()

			if snap.CallActive != tc.wantCallActive {
				t.Errorf("CallActive = %v, want %v (snap=%+v)", snap.CallActive, tc.wantCallActive, snap)
			}
			if snap.ActiveApp != tc.wantApp {
				t.Errorf("ActiveApp = %q, want %q", snap.ActiveApp, tc.wantApp)
			}
			if snap.HasMicStream != tc.wantHasMic {
				t.Errorf("HasMicStream = %v, want %v", snap.HasMicStream, tc.wantHasMic)
			}
			if snap.HasOutStream != tc.wantHasOut {
				t.Errorf("HasOutStream = %v, want %v", snap.HasOutStream, tc.wantHasOut)
			}
		})
	}
}

func TestEvaluate_IgnoresSelfRecorderStreams(t *testing.T) {
	t.Parallel()

	// Even if "ffmpeg", "acta-recorder", "pw-record", or "pw-cat" somehow matched allowedApps,
	// self streams MUST never trigger call detection or keep an output stream alive.
	selfNodes := []struct {
		name string
		rec  nodeRecord
	}{
		{
			name: "acta-recorder app name",
			rec:  nodeRecord{ID: 1, State: "running", MediaClass: "Stream/Input/Audio", AppName: "acta-recorder", Binary: "firefox"},
		},
		{
			name: "acta-recorder node name",
			rec:  nodeRecord{ID: 2, State: "running", MediaClass: "Stream/Input/Audio", NodeName: "pulse.acta-recorder.1", Binary: "zoom"},
		},
		{
			name: "ffmpeg binary",
			rec:  nodeRecord{ID: 3, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "ffmpeg"},
		},
		{
			name: "pw-record binary",
			rec:  nodeRecord{ID: 4, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "pw-record"},
		},
		{
			name: "pw-cat binary",
			rec:  nodeRecord{ID: 5, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "pw-cat"},
		},
	}

	for _, tc := range selfNodes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newTestMonitor([]string{"firefox", "zoom", "ffmpeg", "acta-recorder", "pw-record", "pw-cat"})
			m.nodes = map[int]nodeRecord{
				tc.rec.ID: tc.rec,
				99: {
					ID:         99,
					State:      "running",
					MediaClass: "Stream/Output/Audio",
					AppName:    "Spotify",
					Binary:     "spotify",
				},
			}
			snap := m.Evaluate()
			if snap.CallActive || snap.HasMicStream || snap.ActiveApp != "" {
				t.Fatalf("self stream %s must be ignored, got snap=%+v", tc.name, snap)
			}
		})
	}

	// Self output stream alone must not count as HasOutStream even when an allowed mic is running.
	m := newTestMonitor([]string{"firefox"})
	m.nodes = map[int]nodeRecord{
		1: {ID: 1, State: "running", MediaClass: "Stream/Input/Audio", AppName: "Firefox", Binary: "firefox"},
		2: {ID: 2, State: "running", MediaClass: "Stream/Output/Audio", AppName: "acta-recorder", Binary: "ffmpeg"},
	}
	snap := m.Evaluate()
	if snap.CallActive || snap.HasOutStream {
		t.Fatalf("self output stream must not count as call output, got snap=%+v", snap)
	}
}

func TestMatchAllowed_TokenBoundariesAndLabelPriority(t *testing.T) {
	t.Parallel()

	m := newTestMonitor([]string{"zen", "opera", "meet", "google-chrome", "teams-for-linux", "firefox", "zoom"})

	tests := []struct {
		name      string
		rec       nodeRecord
		wantMatch bool
		wantLabel string
	}{
		// Positive token matches
		{
			name:      "exact binary match",
			rec:       nodeRecord{Binary: "zen-bin", AppName: "Zen Browser"},
			wantMatch: true,
			wantLabel: "zen-bin",
		},
		{
			name:      "flatpak reverse-DNS node name match",
			rec:       nodeRecord{NodeName: "app.zen_browser.zen"},
			wantMatch: true,
			wantLabel: "zen",
		},
		{
			name:      "multi-token hyphenated allowed matches space-separated app name",
			rec:       nodeRecord{AppName: "Google Chrome"},
			wantMatch: true,
			wantLabel: "Google Chrome",
		},
		{
			name:      "multi-token hyphenated allowed matches underscore Flatpak ID",
			rec:       nodeRecord{NodeName: "com.example.teams_for_linux"},
			wantMatch: true,
			wantLabel: "teams-for-linux",
		},
		{
			name:      "binary label takes priority over AppName",
			rec:       nodeRecord{Binary: "firefox-esr", AppName: "Mozilla Firefox"},
			wantMatch: true,
			wantLabel: "firefox-esr",
		},
		{
			name:      "case-insensitive match on uppercase app",
			rec:       nodeRecord{AppName: "ZOOM VoiceEngine"},
			wantMatch: true,
			wantLabel: "ZOOM VoiceEngine",
		},
		{
			name:      "meet domain token matches",
			rec:       nodeRecord{NodeName: "meet.google.com"},
			wantMatch: true,
			wantLabel: "meet",
		},
		// Adversarial negative tests (prevent substring false positives - B3)
		{
			name:      "zen must NOT match zenity",
			rec:       nodeRecord{Binary: "zenity", AppName: "Zenity Dialog"},
			wantMatch: false,
		},
		{
			name:      "zen must NOT match ryzen-controller",
			rec:       nodeRecord{Binary: "ryzen-controller", AppName: "Ryzen Controller"},
			wantMatch: false,
		},
		{
			name:      "opera must NOT match operator",
			rec:       nodeRecord{Binary: "operator", AppName: "Audio Operator"},
			wantMatch: false,
		},
		{
			name:      "meet must NOT match meeting-notes",
			rec:       nodeRecord{Binary: "meeting-notes", AppName: "Meeting Notes"},
			wantMatch: false,
		},
		{
			name:      "empty candidate fields do not match",
			rec:       nodeRecord{},
			wantMatch: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotLabel, gotOK := m.matchAllowed(tc.rec)
			if gotOK != tc.wantMatch {
				t.Fatalf("matchAllowed(%+v) ok = %v, want %v (label=%q)", tc.rec, gotOK, tc.wantMatch, gotLabel)
			}
			if gotLabel != tc.wantLabel {
				t.Fatalf("matchAllowed(%+v) label = %q, want %q", tc.rec, gotLabel, tc.wantLabel)
			}
		})
	}
}

func TestEvaluate_DeterministicActiveAppAcrossMultipleAllowedMics(t *testing.T) {
	t.Parallel()

	m := newTestMonitor([]string{"firefox", "zoom", "slack"})
	m.nodes = map[int]nodeRecord{
		90: {ID: 90, State: "running", MediaClass: "Stream/Input/Audio", Binary: "firefox"},
		15: {ID: 15, State: "running", MediaClass: "Stream/Input/Audio", Binary: "zoom"},
		42: {ID: 42, State: "running", MediaClass: "Stream/Input/Audio", Binary: "slack"},
		50: {ID: 50, State: "running", MediaClass: "Stream/Output/Audio", Binary: "zoom"},
	}

	for i := 0; i < 100; i++ {
		snap := m.Evaluate()
		if !snap.CallActive || snap.ActiveApp != "zoom" {
			t.Fatalf("iteration %d: expected deterministic lowest-ID app 'zoom' with CallActive=true, got %+v", i, snap)
		}
	}
}

func TestConsumeStream_WebRTCCallLifecycleFixture(t *testing.T) {
	t.Parallel()

	f, err := os.Open(filepath.Join("testdata", "webrtc_call_lifecycle.json"))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()

	m := newTestMonitor([]string{"firefox"})
	var snaps []Snapshot
	err = m.consumeStream(f, func(s Snapshot) {
		snaps = append(snaps, s)
	})
	if err == nil || !strings.Contains(err.Error(), "EOF") {
		t.Fatalf("expected EOF error at end of fixture stream, got: %v", err)
	}

	if len(snaps) != 5 {
		t.Fatalf("expected 5 snapshots (one per batch), got %d: %+v", len(snaps), snaps)
	}

	// Batch 1: metadata defaults + mpv passive playback -> CallActive=false
	if snaps[0].CallActive || snaps[0].DefaultSink != "alsa_output.pci-0000_00_1f.3.analog-stereo" ||
		snaps[0].DefaultSource != "alsa_input.pci-0000_00_1f.3.analog-stereo" {
		t.Fatalf("batch 1 unexpected snapshot: %+v", snaps[0])
	}

	// Batch 2: firefox streams created in suspended state -> CallActive=false
	if snaps[1].CallActive {
		t.Fatalf("batch 2 (suspended streams) should not be active: %+v", snaps[1])
	}

	// Batch 3: partial incremental delta (no props resent) flips both nodes to running -> CallActive=true! (B1)
	if !snaps[2].CallActive || snaps[2].ActiveApp != "firefox-esr" {
		t.Fatalf("batch 3 (incremental state delta) expected CallActive=true & firefox-esr, got: %+v", snaps[2])
	}

	// Batch 4: USB headset hot-swap (double-encoded JSON string sink + object source) + self recorder stream
	if !snaps[3].CallActive ||
		snaps[3].DefaultSink != "alsa_output.usb-headset.analog-stereo" ||
		snaps[3].DefaultSource != "alsa_input.usb-headset.mono-fallback" {
		t.Fatalf("batch 4 (hot-swap + self stream) unexpected snapshot: %+v", snaps[3])
	}

	// Batch 5: browser streams destroyed (info: null); self stream still running -> CallActive=false
	if snaps[4].CallActive || snaps[4].ActiveApp != "" || snaps[4].HasMicStream {
		t.Fatalf("batch 5 (node destroy) expected CallActive=false, got: %+v", snaps[4])
	}

	// Verify destroyed nodes were genuinely removed from the map (mutation check M2)
	m.mu.RLock()
	_, has50 := m.nodes[50]
	_, has51 := m.nodes[51]
	m.mu.RUnlock()
	if has50 || has51 {
		t.Fatalf("expected nodes 50 and 51 to be deleted from m.nodes after info:null")
	}

	// Current() must match the last emitted snapshot.
	if cur := m.Current(); cur != snaps[4] {
		t.Fatalf("Current() = %+v, want %+v", cur, snaps[4])
	}
}

func TestEvaluate_MuteCacheTTLExactBoundaryAndPulseFallback(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var muteCalls, pulseCalls int
	mutedVal := false

	m := NewMonitor([]string{"firefox"})
	m.now = func() time.Time { return now }
	m.muteCacheTTL = 3 * time.Second
	m.resolvePulse = func() (string, string) {
		pulseCalls++
		return "pulse_mic", "pulse_sink.monitor"
	}
	m.probeMuted = func() bool {
		muteCalls++
		return mutedVal
	}

	// t = 0: metadata is empty -> resolvePulse called; probeMuted called
	s0 := m.Evaluate()
	if pulseCalls != 1 || muteCalls != 1 {
		t.Fatalf("t=0: pulseCalls=%d muteCalls=%d, want 1, 1", pulseCalls, muteCalls)
	}
	if s0.DefaultSource != "pulse_mic" || s0.DefaultSink != "pulse_sink" || s0.SourceMuted {
		t.Fatalf("t=0 unexpected snap: %+v", s0)
	}

	// Populate metadata defaults so resolvePulse should no longer be called.
	m.applyBatch([]pwObject{{
		ID:   1,
		Type: "PipeWire:Interface:Metadata",
		Metadata: []pwMetaEntry{
			{Key: "default.audio.sink", Value: json.RawMessage(`{"name":"meta_sink"}`)},
			{Key: "default.audio.source", Value: json.RawMessage(`{"name":"meta_mic"}`)},
		},
	}})

	// t = 2.999999999s (1ns before TTL): mute cache MUST hit, pulse fallback NOT called
	mutedVal = true
	now = now.Add(3*time.Second - time.Nanosecond)
	s1 := m.Evaluate()
	if pulseCalls != 1 {
		t.Fatalf("expected resolvePulse not called when metadata present, got %d", pulseCalls)
	}
	if muteCalls != 1 || s1.SourceMuted {
		t.Fatalf("t=TTL-1ns: expected cached muted=false (calls=1), got muted=%v calls=%d", s1.SourceMuted, muteCalls)
	}

	// t = 3.000s (exact TTL): mute cache MUST expire and observe mutedVal=true
	now = now.Add(time.Nanosecond)
	s2 := m.Evaluate()
	if muteCalls != 2 || !s2.SourceMuted {
		t.Fatalf("t=TTL: expected cache miss returning muted=true (calls=2), got muted=%v calls=%d", s2.SourceMuted, muteCalls)
	}
}

func TestParsePactlInfo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		wantMic  string
		wantSink string
	}{
		{
			name: "standard PipeWire-Pulse output",
			input: `Server String: /run/user/1000/pulse/native
Server Name: PulseAudio (on PipeWire 1.2.0)
Default Sink: alsa_output.pci-0000_00_1f.3.analog-stereo
Default Source: alsa_input.usb-mic.mono-fallback
Cookie: 0x1234`,
			wantMic:  "alsa_input.usb-mic.mono-fallback",
			wantSink: "alsa_output.pci-0000_00_1f.3.analog-stereo.monitor",
		},
		{
			name:     "empty output falls back to default",
			input:    "",
			wantMic:  "default",
			wantSink: "default.monitor",
		},
		{
			name:     "missing source only falls back mic",
			input:    "Default Sink: bluez_output.headset\n",
			wantMic:  "default",
			wantSink: "bluez_output.headset.monitor",
		},
		{
			name:     "empty sink value falls back to default.monitor",
			input:    "Default Sink:   \nDefault Source: mic0\n",
			wantMic:  "mic0",
			wantSink: "default.monitor",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mic, sink := parsePactlInfo(tc.input)
			if mic != tc.wantMic || sink != tc.wantSink {
				t.Fatalf("parsePactlInfo() = (%q, %q), want (%q, %q)", mic, sink, tc.wantMic, tc.wantSink)
			}
		})
	}
}

func TestProbeSourceMutedWith(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		wpctlOut  string
		wpctlErr  error
		pactlOut  string
		pactlErr  error
		wantMuted bool
		wantPactl bool
	}{
		{
			name:      "wpctl reports MUTED without calling pactl",
			wpctlOut:  "Volume: 0.72 [MUTED]\n",
			wantMuted: true,
			wantPactl: false,
		},
		{
			name:      "wpctl reports unmuted without falling back to pactl",
			wpctlOut:  "Volume: 1.00\n",
			pactlOut:  "Mute: yes\n",
			wantMuted: false,
			wantPactl: false,
		},
		{
			name:      "wpctl unavailable falls back to pactl yes",
			wpctlErr:  errors.New("not found"),
			pactlOut:  "Mute: yes\n",
			wantMuted: true,
			wantPactl: true,
		},
		{
			name:      "wpctl unavailable falls back to pactl no",
			wpctlErr:  errors.New("not found"),
			pactlOut:  "Mute: no\n",
			wantMuted: false,
			wantPactl: true,
		},
		{
			name:      "both wpctl and pactl unavailable defaults to false",
			wpctlErr:  errors.New("not found"),
			pactlErr:  errors.New("not found"),
			wantMuted: false,
			wantPactl: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calledPactl := false
			got := probeSourceMutedWith(func(name string, args ...string) ([]byte, error) {
				switch name {
				case "wpctl":
					return []byte(tc.wpctlOut), tc.wpctlErr
				case "pactl":
					calledPactl = true
					return []byte(tc.pactlOut), tc.pactlErr
				default:
					t.Fatalf("unexpected command %q", name)
					return nil, errors.New("unexpected")
				}
			})
			if got != tc.wantMuted {
				t.Errorf("muted = %v, want %v", got, tc.wantMuted)
			}
			if calledPactl != tc.wantPactl {
				t.Errorf("calledPactl = %v, want %v", calledPactl, tc.wantPactl)
			}
		})
	}
}

func TestExtractMetaName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "json object", raw: `{"name":"alsa_output.default"}`, want: "alsa_output.default"},
		{name: "double-encoded json string", raw: `"{\"name\":\"alsa_output.usb\"}"`, want: "alsa_output.usb"},
		{name: "plain string", raw: `"alsa_input.mic"`, want: "alsa_input.mic"},
		{name: "empty object", raw: `{}`, want: ""},
		{name: "null", raw: `null`, want: ""},
		{name: "malformed json", raw: `{bad`, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := extractMetaName(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("extractMetaName(%s) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

// TestHelperProcess emulates `pw-dump -m` for real subprocess streaming & restart tests.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_PW_HELPER") != "1" {
		return
	}
	mode := os.Getenv("PW_HELPER_MODE")
	switch mode {
	case "crash-after-active":
		fmt.Println(`[
			{"id":10,"type":"PipeWire:Interface:Node","info":{"state":"running","props":{"media.class":"Stream/Input/Audio","application.process.binary":"firefox"}}},
			{"id":11,"type":"PipeWire:Interface:Node","info":{"state":"running","props":{"media.class":"Stream/Output/Audio","application.process.binary":"firefox"}}}
		]`)
		os.Exit(1)
	case "steady-idle":
		fmt.Println(`[]`)
		// Wait until killed by context cancellation (mimics long-running `pw-dump -m`).
		select {}
	default:
		os.Exit(2)
	}
}

func TestMonitorRun_ReconnectsResetsNodesAndCancelsCleanly(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	m := newTestMonitor([]string{"firefox"})
	m.retryDelay = 10 * time.Millisecond
	m.openStream = func(ctx context.Context) (io.ReadCloser, func() error, error) {
		n := attempts.Add(1)
		mode := "crash-after-active"
		if n >= 2 {
			mode = "steady-idle"
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperProcess$")
		cmd.Env = append(os.Environ(), "GO_WANT_PW_HELPER=1", "PW_HELPER_MODE="+mode)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		return stdout, cmd.Wait, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var observed []bool
	secondSeen := make(chan struct{}, 1)

	runDone := make(chan error, 1)
	go func() {
		runDone <- m.Run(ctx, func(s Snapshot) {
			mu.Lock()
			observed = append(observed, s.CallActive)
			count := len(observed)
			mu.Unlock()
			if count >= 2 {
				select {
				case secondSeen <- struct{}{}:
				default:
				}
			}
		})
	}()

	select {
	case <-secondSeen:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for monitor reconnect; attempts=%d", attempts.Load())
	}

	cancel()
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled on shutdown, got: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Monitor.Run did not exit promptly after context cancellation")
	}

	mu.Lock()
	defer mu.Unlock()
	// Attempt 1 emitted CallActive=true then exited; Attempt 2 wiped stale nodes and emitted empty batch -> CallActive=false!
	if len(observed) < 2 || !observed[0] || observed[1] {
		t.Fatalf("expected [true, false] across crash+reconnect node reset, got %v", observed)
	}
}

func FuzzPipeWireStream(f *testing.F) {
	if raw, err := os.ReadFile(filepath.Join("testdata", "webrtc_call_lifecycle.json")); err == nil {
		f.Add(raw)
	}
	f.Add([]byte(`[{"id":1,"type":"PipeWire:Interface:Node","info":{"state":"running","props":{"media.class":123,"node.name":["a"],"application.name":null}}}]`))
	f.Add([]byte(`[{"id":1,"info":null}][{"id":2,"type":"PipeWire:Interface:Metadata","metadata":[{"key":"default.audio.sink","value":"\"broken"}]}]`))
	f.Add([]byte(`[{"id":-1,"type":"Node","info":"not-an-object"}]`))

	f.Fuzz(func(t *testing.T, data []byte) {
		m := newTestMonitor([]string{"firefox", "zoom", "teams-for-linux"})
		_ = m.consumeStream(strings.NewReader(string(data)), nil)
		snap := m.Evaluate()
		// Structural invariant: CallActive can never be true without both mic and output streams.
		if snap.CallActive && (!snap.HasMicStream || !snap.HasOutStream) {
			t.Fatalf("invariant violation: CallActive=true with HasMicStream=%v HasOutStream=%v", snap.HasMicStream, snap.HasOutStream)
		}
	})
}
