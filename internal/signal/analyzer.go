// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package signal

import (
	"encoding/binary"
	"math"
	"sync"
	"time"
)

// AlertKind identifies each audio signal-loss condition monitored during recording.
type AlertKind string

const (
	AlertMicDead             AlertKind = "mic_dead"
	AlertRemoteSilentAtStart AlertKind = "remote_silent_at_start"
	AlertAsymmetry           AlertKind = "asymmetry"
	AlertDeadAirTimeout      AlertKind = "dead_air_timeout"
)

// Alert represents a detected signal anomaly during an active recording.
type Alert struct {
	Kind    AlertKind
	Message string
	Time    time.Time
}

// Telemetry holds a live snapshot of stereo channel signal levels.
type Telemetry struct {
	MicDBFS      float64 `json:"mic_dbfs"`
	RemoteDBFS   float64 `json:"remote_dbfs"`
	MicActive    bool    `json:"mic_active"`
	RemoteActive bool    `json:"remote_active"`
	MicDeadSec   int     `json:"mic_dead_sec"`
	DeadAirSec   int     `json:"dead_air_sec"`
	ElapsedSec   int     `json:"elapsed_sec"`
	AlertsFired  int     `json:"alerts_fired"`
}

// Thresholds configures the signal analyzer rules.
type Thresholds struct {
	SampleRate         int
	WindowSec          int
	MicZeroAlertSec    int
	RemoteZeroAlertSec int
	AsymmetryAlertSec  int
	DeadAirStopSec     int
	VoiceThresholdDBFS float64
	DigitalZeroDBFS    float64
}

// Analyzer inspects stereo s16le PCM (L=Mic, R=Remote) in fixed windows and emits signal alerts.
type Analyzer struct {
	cfg     Thresholds
	onAlert func(Alert)

	mu              sync.Mutex
	startedAt       time.Time
	sumSqL          float64
	sumSqR          float64
	samplesInWindow int
	windowSamples   int

	micDeadSec         int
	remoteZeroStartSec int
	remoteEverHeard    bool
	asymmetrySec       int
	deadAirSec         int

	firedRemoteStart bool
	firedMicDead     bool
	firedAsymmetry   bool
	firedDeadAir     bool

	telemetry Telemetry
}

func NewAnalyzer(cfg Thresholds, onAlert func(Alert)) *Analyzer {
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = 16000
	}
	if cfg.WindowSec <= 0 {
		cfg.WindowSec = 2
	}
	return &Analyzer{
		cfg:           cfg,
		onAlert:       onAlert,
		startedAt:     time.Now(),
		windowSamples: cfg.SampleRate * cfg.WindowSec,
		telemetry: Telemetry{
			MicDBFS:    -120.0,
			RemoteDBFS: -120.0,
		},
	}
}

// FeedPCM ingests raw stereo signed 16-bit little-endian PCM bytes (4 bytes per frame: L, R).
func (a *Analyzer) FeedPCM(buf []byte, micSystemMuted bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	n := len(buf) &^ 3
	for i := 0; i < n; i += 4 {
		l := float64(int16(binary.LittleEndian.Uint16(buf[i : i+2])))
		r := float64(int16(binary.LittleEndian.Uint16(buf[i+2 : i+4])))
		a.sumSqL += l * l
		a.sumSqR += r * r
		a.samplesInWindow++

		if a.samplesInWindow >= a.windowSamples {
			a.evaluateWindowLocked(micSystemMuted)
			a.sumSqL = 0
			a.sumSqR = 0
			a.samplesInWindow = 0
		}
	}
}

func rmsToDBFS(sumSq float64, count int) float64 {
	if count <= 0 || sumSq <= 0 {
		return -120.0
	}
	rms := math.Sqrt(sumSq/float64(count)) / 32768.0
	if rms <= 1e-6 {
		return -120.0
	}
	return 20.0 * math.Log10(rms)
}

func (a *Analyzer) evaluateWindowLocked(micSystemMuted bool) {
	dbL := rmsToDBFS(a.sumSqL, a.samplesInWindow)
	dbR := rmsToDBFS(a.sumSqR, a.samplesInWindow)

	dt := a.cfg.WindowSec
	micDead := micSystemMuted || dbL <= a.cfg.DigitalZeroDBFS
	remoteDead := dbR <= a.cfg.DigitalZeroDBFS
	micVoice := !micSystemMuted && dbL >= a.cfg.VoiceThresholdDBFS
	remoteVoice := dbR >= a.cfg.VoiceThresholdDBFS

	// Rule 1: Mic digital zero or hardware/system mute
	if micDead {
		a.micDeadSec += dt
		if a.cfg.MicZeroAlertSec > 0 && a.micDeadSec >= a.cfg.MicZeroAlertSec && !a.firedMicDead {
			a.firedMicDead = true
			a.emitLocked(AlertMicDead, "Your microphone is sending no signal (check hardware mute or connection).")
		}
	} else {
		a.micDeadSec = 0
		a.firedMicDead = false
	}

	// Rule 2: Remote channel silent during initial window
	if !remoteDead {
		a.remoteEverHeard = true
	} else if !a.remoteEverHeard {
		a.remoteZeroStartSec += dt
		if a.cfg.RemoteZeroAlertSec > 0 && a.remoteZeroStartSec >= a.cfg.RemoteZeroAlertSec && !a.firedRemoteStart {
			a.firedRemoteStart = true
			a.emitLocked(AlertRemoteSilentAtStart, "No incoming audio detected on the remote channel (check your audio output).")
		}
	}

	// Rule 3: Prolonged one-sided voice asymmetry (device/headset switch mid-call)
	if (micVoice && remoteDead) || (remoteVoice && micDead) {
		a.asymmetrySec += dt
		if a.cfg.AsymmetryAlertSec > 0 && a.asymmetrySec >= a.cfg.AsymmetryAlertSec && !a.firedAsymmetry {
			a.firedAsymmetry = true
			a.emitLocked(AlertAsymmetry, "Audio is only arriving on one channel for an extended period (possible device switch).")
		}
	} else if micVoice && remoteVoice {
		a.asymmetrySec = 0
		a.firedAsymmetry = false
	}

	// Rule 4: Dead air on both channels -> auto-stop
	if !micVoice && !remoteVoice {
		a.deadAirSec += dt
		if a.cfg.DeadAirStopSec > 0 && a.deadAirSec >= a.cfg.DeadAirStopSec && !a.firedDeadAir {
			a.firedDeadAir = true
			a.emitLocked(AlertDeadAirTimeout, "Extended silence on both channels; automatically stopping the session.")
		}
	} else {
		a.deadAirSec = 0
	}

	a.telemetry.MicDBFS = math.Round(dbL*10) / 10
	a.telemetry.RemoteDBFS = math.Round(dbR*10) / 10
	a.telemetry.MicActive = micVoice
	a.telemetry.RemoteActive = remoteVoice
	a.telemetry.MicDeadSec = a.micDeadSec
	a.telemetry.DeadAirSec = a.deadAirSec
	a.telemetry.ElapsedSec = int(time.Since(a.startedAt).Seconds())
}

func (a *Analyzer) emitLocked(kind AlertKind, msg string) {
	a.telemetry.AlertsFired++
	if a.onAlert != nil {
		alert := Alert{Kind: kind, Message: msg, Time: time.Now()}
		go a.onAlert(alert)
	}
}

// Snapshot returns a thread-safe copy of the latest signal telemetry.
func (a *Analyzer) Snapshot() Telemetry {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.telemetry
	t.ElapsedSec = int(time.Since(a.startedAt).Seconds())
	return t
}
