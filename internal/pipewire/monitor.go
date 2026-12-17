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

	mu            sync.RWMutex
	nodes         map[int]nodeRecord
	defaultSink   string
	defaultSource string
	lastSnap      Snapshot
}

func NewMonitor(allowedApps []string) *Monitor {
	lower := make([]string, 0, len(allowedApps))
	for _, a := range allowedApps {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" {
			lower = append(lower, a)
		}
	}
	return &Monitor{
		allowedApps: lower,
		nodes:       make(map[int]nodeRecord),
	}
}

// Run streams PipeWire updates until ctx is canceled, invoking onChange whenever relevant state changes.
func (m *Monitor) Run(ctx context.Context, onChange func(Snapshot)) error {
	for {
		err := m.runOnce(ctx, onChange)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("[pipewire] pw-dump -m terminó (%v); reintentando en 2s...", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (m *Monitor) runOnce(ctx context.Context, onChange func(Snapshot)) error {
	cmd := exec.CommandContext(ctx, "pw-dump", "-m")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	m.mu.Lock()
	m.nodes = make(map[int]nodeRecord)
	m.mu.Unlock()

	dec := json.NewDecoder(stdout)
	for {
		var batch []pwObject
		if err := dec.Decode(&batch); err != nil {
			_ = cmd.Wait()
			if err == io.EOF {
				return fmt.Errorf("EOF en pw-dump")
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

		if strings.Contains(obj.Type, "Metadata") && len(obj.Metadata) > 0 {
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

		if strings.Contains(obj.Type, "Node") && trimmedInfo != "" && trimmedInfo != "null" {
			var info pwNodeInfo
			if err := json.Unmarshal(obj.Info, &info); err != nil {
				continue
			}
			rec := nodeRecord{
				ID:         obj.ID,
				State:      strings.ToLower(info.State),
				MediaClass: strProp(info.Props, "media.class"),
				NodeName:   strProp(info.Props, "node.name"),
				AppName:    strProp(info.Props, "application.name"),
				Binary:     strProp(info.Props, "application.process.binary"),
			}
			m.nodes[obj.ID] = rec
		}
	}
}

// Evaluate computes the current CallSnapshot from the tracked PipeWire graph.
func (m *Monitor) Evaluate() Snapshot {
	m.mu.RLock()
	var micApp string
	var hasMic bool
	var hasOut bool
	var hasAnyRunningOut bool

	for _, n := range m.nodes {
		if isSelfStream(n) {
			continue
		}
		if n.State != "running" {
			continue
		}
		switch n.MediaClass {
		case "Stream/Input/Audio":
			if app, ok := m.matchAllowed(n); ok {
				hasMic = true
				if micApp == "" {
					micApp = app
				}
			}
		case "Stream/Output/Audio":
			hasAnyRunningOut = true
			if _, ok := m.matchAllowed(n); ok {
				hasOut = true
			}
		}
	}
	defSink := m.defaultSink
	defSource := m.defaultSource
	m.mu.RUnlock()

	if defSink == "" || defSource == "" {
		ps, pm := ResolvePulseDefaults()
		if defSource == "" {
			defSource = ps
		}
		if defSink == "" {
			defSink = strings.TrimSuffix(pm, ".monitor")
		}
	}

	callActive := hasMic && (hasOut || hasAnyRunningOut)
	if hasMic && !callActive {
		m.mu.RLock()
		for _, n := range m.nodes {
			if !isSelfStream(n) && n.MediaClass == "Stream/Output/Audio" {
				if _, ok := m.matchAllowed(n); ok {
					callActive = true
					break
				}
			}
		}
		m.mu.RUnlock()
	}

	snap := Snapshot{
		CallActive:    callActive,
		ActiveApp:     micApp,
		HasMicStream:  hasMic,
		HasOutStream:  hasOut || hasAnyRunningOut,
		DefaultSink:   defSink,
		DefaultSource: defSource,
		SourceMuted:   IsDefaultSourceMuted(),
		UpdatedAt:     time.Now(),
	}

	m.mu.Lock()
	m.lastSnap = snap
	m.mu.Unlock()
	return snap
}

// Current returns the most recent snapshot.
func (m *Monitor) Current() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastSnap
}

func (m *Monitor) matchAllowed(n nodeRecord) (string, bool) {
	candidates := []string{
		strings.ToLower(n.Binary),
		strings.ToLower(n.AppName),
		strings.ToLower(n.NodeName),
	}
	for _, allowed := range m.allowedApps {
		for _, c := range candidates {
			if c != "" && strings.Contains(c, allowed) {
				label := n.Binary
				if label == "" {
					label = n.AppName
				}
				if label == "" {
					label = allowed
				}
				return label, true
			}
		}
	}
	return "", false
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
		return s
	}
	return ""
}

// ResolvePulseDefaults queries `pactl info` (PipeWire-Pulse) for the active mic source and sink monitor.
func ResolvePulseDefaults() (micSource string, sinkMonitor string) {
	out, err := exec.Command("pactl", "info").Output()
	if err != nil {
		return "default", "default.monitor"
	}
	for _, line := range strings.Split(string(out), "\n") {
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
)

// IsDefaultSourceMuted checks WirePlumber (`wpctl`) or `pactl` for system-level mic mute
// with a short 3-second cache to avoid spawning subprocesses on rapid PipeWire events.
func IsDefaultSourceMuted() bool {
	muteCacheMu.Lock()
	if time.Since(muteCacheAt) < 3*time.Second {
		val := muteCacheVal
		muteCacheMu.Unlock()
		return val
	}
	muteCacheMu.Unlock()

	muted := false
	if out, err := exec.Command("wpctl", "get-volume", "@DEFAULT_AUDIO_SOURCE@").Output(); err == nil {
		muted = strings.Contains(strings.ToUpper(string(out)), "MUTED")
	} else if out, err := exec.Command("pactl", "get-source-mute", "@DEFAULT_SOURCE@").Output(); err == nil {
		muted = strings.Contains(strings.ToLower(string(out)), "yes")
	}

	muteCacheMu.Lock()
	muteCacheVal = muted
	muteCacheAt = time.Now()
	muteCacheMu.Unlock()
	return muted
}
