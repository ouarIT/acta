// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipewire

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// Snapshot describes the current state of relevant PipeWire streams and default devices.
type Snapshot struct {
	CallActive    bool      `json:"call_active"`
	ActiveApp     string    `json:"active_app"`
	HasMicStream  bool      `json:"has_mic_stream"`
	HasOutStream  bool      `json:"has_out_stream"`
	DefaultSink   string    `json:"default_sink"`
	DefaultSource string    `json:"default_source"`
	SourceMuted   bool      `json:"source_muted"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type pwObject struct {
	ID       int             `json:"id"`
	Type     string          `json:"type"`
	Info     json.RawMessage `json:"info"`
	Metadata []pwMetaEntry   `json:"metadata"`
}

type pwNodeInfo struct {
	State string                 `json:"state"`
	Props map[string]interface{} `json:"props"`
}

type pwMetaEntry struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type nodeRecord struct {
	ID         int
	State      string
	MediaClass string
	NodeName   string
	AppName    string
	Binary     string
}

// Monitor watches `pw-dump -m` continuously and emits snapshots whenever call or device state changes.
type Monitor struct {
	allowedApps []string
	allowedToks [][]string

	now          func() time.Time
	retryDelay   time.Duration
	openStream   func(ctx context.Context) (io.ReadCloser, func() error, error)
	resolvePulse func() (string, string)
	probeMuted   func() bool
	muteCacheTTL time.Duration

	mu            sync.RWMutex
	nodes         map[int]nodeRecord
	defaultSink   string
	defaultSource string
	lastSnap      Snapshot
	muteCacheAt   time.Time
	muteCacheVal  bool
	muteCacheSet  bool
}

func NewMonitor(allowedApps []string) *Monitor {
	lower := make([]string, 0, len(allowedApps))
	toks := make([][]string, 0, len(allowedApps))
	for _, a := range allowedApps {
		a = strings.ToLower(strings.TrimSpace(a))
		t := splitTokens(a)
		if a != "" && len(t) > 0 {
			lower = append(lower, a)
			toks = append(toks, t)
		}
	}
	return &Monitor{
		allowedApps:  lower,
		allowedToks:  toks,
		now:          time.Now,
		retryDelay:   2 * time.Second,
		openStream:   defaultOpenStream,
		resolvePulse: ResolvePulseDefaults,
		probeMuted:   probeDefaultSourceMutedUncached,
		muteCacheTTL: 3 * time.Second,
		nodes:        make(map[int]nodeRecord),
	}
}

func defaultOpenStream(ctx context.Context) (io.ReadCloser, func() error, error) {
	cmd := exec.CommandContext(ctx, "pw-dump", "-m")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return stdout, cmd.Wait, nil
}

// Run streams PipeWire updates until ctx is canceled, invoking onChange whenever PipeWire emits updates.
func (m *Monitor) Run(ctx context.Context, onChange func(Snapshot)) error {
	retryDelay := m.retryDelay
	if retryDelay <= 0 {
		retryDelay = 2 * time.Second
	}
	for {
		err := m.runOnce(ctx, onChange)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("[pipewire] pw-dump -m exited (%v); retrying in %s...", err, retryDelay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryDelay):
		}
	}
}

func (m *Monitor) runOnce(ctx context.Context, onChange func(Snapshot)) error {
	r, waitFn, err := m.openStream(ctx)
	if err != nil {
		return err
	}

	m.mu.Lock()
	m.nodes = make(map[int]nodeRecord)
	m.mu.Unlock()

	err = m.consumeStream(r, onChange)
	_ = r.Close()
	if waitFn != nil {
		_ = waitFn()
	}
	return err
}

func (m *Monitor) consumeStream(r io.Reader, onChange func(Snapshot)) error {
	dec := json.NewDecoder(r)
	for {
		var batch []pwObject
		if err := dec.Decode(&batch); err != nil {
			if err == io.EOF {
				return fmt.Errorf("EOF from pw-dump")
			}
			return err
		}
		m.applyBatch(batch)
		snap := m.Evaluate()
		if onChange != nil {
			onChange(snap)
		}
	}
}

func (m *Monitor) applyBatch(batch []pwObject) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, obj := range batch {
		trimmedInfo := strings.TrimSpace(string(obj.Info))
		if trimmedInfo == "" || trimmedInfo == "null" {
			if len(obj.Metadata) == 0 {
				delete(m.nodes, obj.ID)
				continue
			}
		}

		if len(obj.Metadata) > 0 && (obj.Type == "" || strings.Contains(obj.Type, "Metadata")) {
			for _, entry := range obj.Metadata {
				switch entry.Key {
				case "default.audio.sink":
					if name := extractMetaName(entry.Value); name != "" {
						m.defaultSink = name
					}
				case "default.audio.source":
					if name := extractMetaName(entry.Value); name != "" {
						m.defaultSource = name
					}
				}
			}
			continue
		}

		prev, exists := m.nodes[obj.ID]
		if (strings.Contains(obj.Type, "Node") || (obj.Type == "" && exists)) && trimmedInfo != "" && trimmedInfo != "null" {
			var info pwNodeInfo
			if err := json.Unmarshal(obj.Info, &info); err != nil {
				continue
			}
			rec := prev
			rec.ID = obj.ID
			if info.State != "" {
				rec.State = strings.ToLower(info.State)
			}
			if v := strProp(info.Props, "media.class"); v != "" {
				rec.MediaClass = v
			}
			if v := strProp(info.Props, "node.name"); v != "" {
				rec.NodeName = v
			}
			if v := strProp(info.Props, "application.name"); v != "" {
				rec.AppName = v
			}
			if v := strProp(info.Props, "application.process.binary"); v != "" {
				rec.Binary = v
			}
			m.nodes[obj.ID] = rec
		}
	}
}

// Evaluate computes the current CallSnapshot from the tracked PipeWire graph.
func (m *Monitor) Evaluate() Snapshot {
	m.mu.RLock()
	ids := make([]int, 0, len(m.nodes))
	for id := range m.nodes {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	type appStreams struct {
		hasInput   bool
		inputID    int
		inputLabel string
		hasOutput  bool
	}
	apps := make([]appStreams, len(m.allowedToks))
	var firstInputLabel string

	for _, id := range ids {
		n := m.nodes[id]
		if isSelfStream(n) || n.State != "running" {
			continue
		}
		switch n.MediaClass {
		case "Stream/Input/Audio":
			matched := m.matchAllowedIndices(n)
			for _, idx := range matched {
				if !apps[idx].hasInput {
					apps[idx].hasInput = true
					apps[idx].inputID = id
					apps[idx].inputLabel = m.labelForNode(n, idx)
				}
			}
			if len(matched) > 0 && firstInputLabel == "" {
				firstInputLabel = m.labelForNode(n, matched[0])
			}
		case "Stream/Output/Audio":
			for _, idx := range m.matchAllowedIndices(n) {
				apps[idx].hasOutput = true
			}
		}
	}

	var hasMic bool
	var hasOut bool
	var callActive bool
	activeLabel := ""
	activeInputID := 0
	for _, app := range apps {
		if app.hasInput {
			hasMic = true
		}
		if app.hasOutput {
			hasOut = true
		}
		if app.hasInput && app.hasOutput {
			callActive = true
			if activeLabel == "" || app.inputID < activeInputID {
				activeLabel = app.inputLabel
				activeInputID = app.inputID
			}
		}
	}
	activeApp := firstInputLabel
	if activeLabel != "" {
		activeApp = activeLabel
	}

	defSink := m.defaultSink
	defSource := m.defaultSource
	m.mu.RUnlock()

	if defSink == "" || defSource == "" {
		ps, pm := m.resolvePulse()
		if defSource == "" {
			defSource = ps
		}
		if defSink == "" {
			defSink = strings.TrimSuffix(pm, ".monitor")
		}
	}

	// A call requires a running input and a running output belonging to the
	// same allowed app. Audio from another app (even another allowed app) must
	// never satisfy the output side of a different app's microphone stream.
	snap := Snapshot{
		CallActive:    callActive,
		ActiveApp:     activeApp,
		HasMicStream:  hasMic,
		HasOutStream:  hasOut,
		DefaultSink:   defSink,
		DefaultSource: defSource,
		SourceMuted:   m.sourceMuted(),
		UpdatedAt:     m.now(),
	}

	m.mu.Lock()
	m.lastSnap = snap
	m.mu.Unlock()
	return snap
}

func (m *Monitor) sourceMuted() bool {
	now := m.now()
	m.mu.RLock()
	if m.muteCacheSet && now.Sub(m.muteCacheAt) < m.muteCacheTTL {
		val := m.muteCacheVal
		m.mu.RUnlock()
		return val
	}
	m.mu.RUnlock()

	muted := m.probeMuted()

	m.mu.Lock()
	m.muteCacheVal = muted
	m.muteCacheAt = m.now()
	m.muteCacheSet = true
	m.mu.Unlock()
	return muted
}

// Current returns the most recent snapshot.
func (m *Monitor) Current() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastSnap
}

func (m *Monitor) matchAllowedIndices(n nodeRecord) []int {
	candidates := [][]string{
		splitTokens(n.Binary),
		splitTokens(n.AppName),
		splitTokens(n.NodeName),
	}
	var matched []int
	for i, allowedToks := range m.allowedToks {
		for _, c := range candidates {
			if containsTokenSeq(c, allowedToks) {
				matched = append(matched, i)
				break
			}
		}
	}
	return matched
}

func (m *Monitor) labelForNode(n nodeRecord, allowedIdx int) string {
	label := n.Binary
	if label == "" {
		label = n.AppName
	}
	if label == "" {
		label = m.allowedApps[allowedIdx]
	}
	return label
}

func (m *Monitor) matchAllowed(n nodeRecord) (string, bool) {
	matched := m.matchAllowedIndices(n)
	if len(matched) == 0 {
		return "", false
	}
	return m.labelForNode(n, matched[0]), true
}

func splitTokens(s string) []string {
	s = strings.ToLower(s)
	return strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
}

func containsTokenSeq(haystack, needle []string) bool {
	if len(needle) == 0 || len(needle) > len(haystack) {
		return false
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func isSelfStream(n nodeRecord) bool {
	app := strings.ToLower(n.AppName)
	bin := strings.ToLower(n.Binary)
	name := strings.ToLower(n.NodeName)
	return strings.Contains(app, "acta-recorder") ||
		strings.Contains(name, "acta-recorder") ||
		bin == "ffmpeg" || bin == "pw-record" || bin == "pw-cat"
}

func strProp(props map[string]interface{}, key string) string {
	if props == nil {
		return ""
	}
	v, ok := props[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return s
	}
	return fmt.Sprint(v)
}

func extractMetaName(raw json.RawMessage) string {
	var obj struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Name != "" {
		return obj.Name
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		trimmed := strings.TrimSpace(s)
		if strings.HasPrefix(trimmed, "{") {
			var inner struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(trimmed), &inner); err == nil && inner.Name != "" {
				return inner.Name
			}
		}
		return trimmed
	}
	return ""
}

// ResolvePulseDefaults queries `pactl info` (PipeWire-Pulse) for the active mic source and sink monitor.
func ResolvePulseDefaults() (micSource string, sinkMonitor string) {
	out, err := exec.Command("pactl", "info").Output()
	if err != nil {
		return "default", "default.monitor"
	}
	return parsePactlInfo(string(out))
}

func parsePactlInfo(out string) (micSource string, sinkMonitor string) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Default Source:") {
			micSource = strings.TrimSpace(strings.TrimPrefix(line, "Default Source:"))
		} else if strings.HasPrefix(line, "Default Sink:") {
			sink := strings.TrimSpace(strings.TrimPrefix(line, "Default Sink:"))
			if sink != "" {
				sinkMonitor = sink + ".monitor"
			}
		}
	}
	if micSource == "" {
		micSource = "default"
	}
	if sinkMonitor == "" {
		sinkMonitor = "default.monitor"
	}
	return micSource, sinkMonitor
}

var (
	muteCacheMu  sync.Mutex
	muteCacheAt  time.Time
	muteCacheVal bool
	muteCacheSet bool
)

// IsDefaultSourceMuted checks WirePlumber (`wpctl`) or `pactl` for system-level mic mute
// with a short 3-second cache to avoid spawning subprocesses on rapid PipeWire events.
func IsDefaultSourceMuted() bool {
	muteCacheMu.Lock()
	if muteCacheSet && time.Since(muteCacheAt) < 3*time.Second {
		val := muteCacheVal
		muteCacheMu.Unlock()
		return val
	}
	muteCacheMu.Unlock()

	muted := probeDefaultSourceMutedUncached()

	muteCacheMu.Lock()
	muteCacheVal = muted
	muteCacheAt = time.Now()
	muteCacheSet = true
	muteCacheMu.Unlock()
	return muted
}

func probeDefaultSourceMutedUncached() bool {
	return probeSourceMutedWith(func(name string, args ...string) ([]byte, error) {
		return exec.Command(name, args...).Output()
	})
}

func probeSourceMutedWith(runCmd func(name string, args ...string) ([]byte, error)) bool {
	if out, err := runCmd("wpctl", "get-volume", "@DEFAULT_AUDIO_SOURCE@"); err == nil {
		return strings.Contains(strings.ToUpper(string(out)), "MUTED")
	}
	if out, err := runCmd("pactl", "get-source-mute", "@DEFAULT_SOURCE@"); err == nil {
		return strings.Contains(strings.ToLower(string(out)), "yes")
	}
	return false
}
