// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/notify"
	"github.com/ouarIT/acta/internal/pipewire"
	"github.com/ouarIT/acta/internal/pipeline"
	"github.com/ouarIT/acta/internal/recorder"
	"github.com/ouarIT/acta/internal/signal"
)

type State string

const (
	StateWatching      State = "vigilando"
	StatePreValidation State = "pre_validacion"
	StateRecording     State = "grabando"
	StateGracePause    State = "pausa_gracia"
	StatePausedManual  State = "pausado_manual"
)

// StatusResponse is returned by the daemon UNIX socket for `acta status`.
type StatusResponse struct {
	State         State             `json:"state"`
	Profile       string            `json:"profile"`
	ActiveApp     string            `json:"active_app,omitempty"`
	PausedUntil   *time.Time        `json:"paused_until,omitempty"`
	Telemetry     *signal.Telemetry `json:"telemetry,omitempty"`
	ProcessingJob string            `json:"processing_job,omitempty"`
	QueuedJobs    int               `json:"queued_jobs"`
	DefaultSink   string            `json:"default_sink,omitempty"`
	DefaultSource string            `json:"default_source,omitempty"`
	SourceMuted   bool              `json:"source_muted"`
}

// IPCRequest is sent by CLI control subcommands to the running daemon.
type IPCRequest struct {
	Action   string `json:"action"` // "status", "pause", "resume", "stop"
	Duration string `json:"duration,omitempty"`
}

// IPCResponse is sent back by the daemon to CLI clients.
type IPCResponse struct {
	OK      bool            `json:"ok"`
	Message string          `json:"message,omitempty"`
	Status  *StatusResponse `json:"status,omitempty"`
}

// Daemon coordinates PipeWire call detection, automatic stereo recording, signal telemetry,
// desktop notifications, sequential post-processing, and UNIX socket control.
type Daemon struct {
	cfg      *config.Config
	notifier *notify.Notifier
	monitor  *pipewire.Monitor
	worker   *pipeline.Worker

	mu            sync.Mutex
	state         State
	activeApp     string
	preValSince   time.Time
	graceSince    time.Time
	pausedUntil   *time.Time
	session       *recorder.Session
	analyzer      *signal.Analyzer
	lastSink      string
	lastSource    string
	deadAirStopCh chan struct{}
}

func New(cfg *config.Config) *Daemon {
	notifier := notify.New(cfg.NotificationsEnabled)
	return &Daemon{
		cfg:           cfg,
		notifier:      notifier,
		monitor:       pipewire.NewMonitor(cfg.AllowedApps),
		worker:        pipeline.NewWorker(cfg, notifier),
		state:         StateWatching,
		deadAirStopCh: make(chan struct{}, 1),
	}
}

// Run starts the daemon loop, PipeWire watcher, worker queue, and UNIX IPC server.
func (d *Daemon) Run(ctx context.Context) error {
	d.worker.Start(ctx)

	if err := d.startIPCServer(ctx); err != nil {
		return err
	}

	snapCh := make(chan pipewire.Snapshot, 16)
	go func() {
		_ = d.monitor.Run(ctx, func(snap pipewire.Snapshot) {
			select {
			case snapCh <- snap:
			default:
				select {
				case <-snapCh:
				default:
				}
				snapCh <- snap
			}
		})
	}()

	log.Printf("[daemon] iniciado (perfil=%s, salida=%s, apps=%d)",
		d.cfg.Profile, d.cfg.OutputDir, len(d.cfg.AllowedApps))
	d.notifier.Info("daemon-start", "Acta activo", "Vigilando llamadas de videoconferencia automáticamente.", 10*time.Second)

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			d.shutdownRecording()
			return nil
		case snap := <-snapCh:
			d.handleTick(snap)
		case <-d.deadAirStopCh:
			d.finishRecording("auto-cierre por silencio prolongado")
		case <-ticker.C:
			d.handleTick(d.monitor.Current())
		}
	}
}

func (d *Daemon) handleTick(snap pipewire.Snapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := time.Now()

	if d.state == StatePausedManual {
		if d.pausedUntil != nil && now.After(*d.pausedUntil) {
			d.pausedUntil = nil
			d.state = StateWatching
			log.Printf("[daemon] pausa manual expirada -> vigilando")
			d.notifier.Info("resume", "Acta reanudado", "Vigilancia automática activa nuevamente.", 5*time.Second)
		}
		return
	}

	switch d.state {
	case StateWatching:
		if snap.CallActive {
			d.state = StatePreValidation
			d.preValSince = now
			d.activeApp = snap.ActiveApp
			log.Printf("[daemon] posible llamada detectada (%s); validando %ds...", snap.ActiveApp, d.cfg.DebounceStartSec)
		}

	case StatePreValidation:
		if !snap.CallActive {
			d.state = StateWatching
			d.activeApp = ""
			return
		}
		if now.Sub(d.preValSince) >= time.Duration(d.cfg.DebounceStartSec)*time.Second {
			d.startRecordingLocked(snap)
		}

	case StateRecording:
		if (snap.DefaultSink != "" && snap.DefaultSink != d.lastSink) ||
			(snap.DefaultSource != "" && snap.DefaultSource != d.lastSource) {
			d.lastSink = snap.DefaultSink
			d.lastSource = snap.DefaultSource
			if d.session != nil {
				if rotated, err := d.session.RotateIfDevicesChanged(); err != nil {
					log.Printf("[daemon] error re-enlazando dispositivo: %v", err)
				} else if rotated {
					d.notifier.Info("device-swap", "Cambio de audio detectado", "Re-enlazado automáticamente al nuevo dispositivo en PipeWire.", 15*time.Second)
				}
			}
		}

		if !snap.CallActive {
			d.state = StateGracePause
			d.graceSince = now
			if d.session != nil {
				d.session.PauseSegment()
			}
			log.Printf("[daemon] flujo de llamada cerrado; ventana de gracia de %ds...", d.cfg.ReconnectGraceSec)
		}

	case StateGracePause:
		if snap.CallActive {
			if d.session != nil {
				if err := d.session.ResumeSegment(); err != nil {
					log.Printf("[daemon] error reanudando segmento tras reconexión: %v", err)
				} else {
					d.state = StateRecording
					log.Printf("[daemon] llamada reconectada dentro de la ventana de gracia -> continuando misma sesión")
					return
				}
			}
		}
		if now.Sub(d.graceSince) >= time.Duration(d.cfg.ReconnectGraceSec)*time.Second {
			d.finishRecordingLocked("fin de llamada")
		}
	}
}

func (d *Daemon) startRecordingLocked(snap pipewire.Snapshot) {
	thresholds := signal.Thresholds{
		SampleRate:         16000,
		WindowSec:          2,
		MicZeroAlertSec:    d.cfg.MicZeroAlertSec,
		RemoteZeroAlertSec: d.cfg.RemoteZeroAlertSec,
		AsymmetryAlertSec:  d.cfg.AsymmetryAlertSec,
		DeadAirStopSec:     d.cfg.DeadAirStopSec,
		VoiceThresholdDBFS: d.cfg.VoiceThresholdDBFS,
		DigitalZeroDBFS:    d.cfg.DigitalZeroDBFS,
	}

	analyzer := signal.NewAnalyzer(thresholds, func(a signal.Alert) {
		log.Printf("[signal] ALERTA (%s): %s", a.Kind, a.Message)
		switch a.Kind {
		case signal.AlertMicDead:
			d.notifier.Warn("sig-mic-dead", "Sin señal de micrófono", a.Message, 60*time.Second)
		case signal.AlertRemoteSilentAtStart:
			d.notifier.Warn("sig-remote-start", "Sin audio remoto de llamada", a.Message, 60*time.Second)
		case signal.AlertAsymmetry:
			d.notifier.Warn("sig-asymmetry", "Posible pérdida de señal en un canal", a.Message, 120*time.Second)
			d.mu.Lock()
			sess := d.session
			d.mu.Unlock()
			if sess != nil {
				_, _ = sess.RotateIfDevicesChanged()
			}
		case signal.AlertDeadAirTimeout:
			d.notifier.Info("sig-deadair", "Grabación detenida por inactividad", a.Message, 10*time.Second)
			select {
			case d.deadAirStopCh <- struct{}{}:
			default:
			}
		}
	})

	sess, err := recorder.StartSession(analyzer)
	if err != nil {
		log.Printf("[daemon] error iniciando grabación: %v", err)
		d.notifier.Warn("rec-err", "Error iniciando grabación", err.Error(), 30*time.Second)
		d.state = StateWatching
		return
	}

	d.session = sess
	d.analyzer = analyzer
	d.state = StateRecording
	d.lastSink = snap.DefaultSink
	d.lastSource = snap.DefaultSource

	if snap.SourceMuted {
		d.notifier.Warn("preflight-mute", "Grabación iniciada (micrófono muteado)",
			fmt.Sprintf("Grabando %s, pero tu micrófono aparece muteado en el sistema.", d.activeApp), 30*time.Second)
	} else {
		d.notifier.Info("rec-start", "Grabando sesión automáticamente",
			fmt.Sprintf("Detectada llamada en %s (solo audio, 100%% local).", d.activeApp), 10*time.Second)
	}
	log.Printf("[daemon] grabación iniciada para %s", d.activeApp)
}

func (d *Daemon) finishRecording(reason string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.finishRecordingLocked(reason)
}

func (d *Daemon) finishRecordingLocked(reason string) {
	sess := d.session
	app := d.activeApp
	d.session = nil
	d.analyzer = nil
	d.activeApp = ""
	d.state = StateWatching

	if sess == nil {
		return
	}

	audioPath, dur, err := sess.Finish()
	if err != nil {
		log.Printf("[daemon] cierre sin audio válido (%s): %v", reason, err)
		return
	}
	if dur < time.Duration(d.cfg.MinDurationSec)*time.Second {
		log.Printf("[daemon] sesión corta (%s < %ds) descartada automáticamente (%s)",
			dur.Round(time.Second), d.cfg.MinDurationSec, reason)
		_ = os.Remove(audioPath)
		return
	}

	log.Printf("[daemon] sesión finalizada (%s, duración=%s). Encolando transcripción y acta...",
		reason, dur.Round(time.Second))
	d.notifier.Info("rec-stop", "Sesión finalizada",
		fmt.Sprintf("Duración: %s. Procesando transcripción y acuerdos en segundo plano...", dur.Round(time.Second)), 5*time.Second)

	d.worker.Enqueue(pipeline.Job{
		AudioPath:   audioPath,
		AppName:     app,
		StartedAt:   sess.StartedAt(),
		StereoSplit: true,
		DeleteSrc:   true,
	})
}

func (d *Daemon) shutdownRecording() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != nil {
		d.finishRecordingLocked("apagado del servicio")
	}
}

func (d *Daemon) getStatus() *StatusResponse {
	d.mu.Lock()
	defer d.mu.Unlock()

	snap := d.monitor.Current()
	procJob, queued := d.worker.QueueStatus()
	st := &StatusResponse{
		State:         d.state,
		Profile:       d.cfg.Profile,
		ActiveApp:     d.activeApp,
		PausedUntil:   d.pausedUntil,
		ProcessingJob: procJob,
		QueuedJobs:    queued,
		DefaultSink:   snap.DefaultSink,
		DefaultSource: snap.DefaultSource,
		SourceMuted:   snap.SourceMuted,
	}
	if d.analyzer != nil {
		t := d.analyzer.Snapshot()
		st.Telemetry = &t
	}
	return st
}

func (d *Daemon) startIPCServer(ctx context.Context) error {
	sockPath := config.SocketPath()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return err
	}
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("no se pudo abrir socket %s: %w", sockPath, err)
	}

	go func() {
		<-ctx.Done()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go d.handleIPCConn(conn)
		}
	}()
	return nil
}

func (d *Daemon) handleIPCConn(conn net.Conn) {
	defer conn.Close()
	var req IPCRequest
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}

	var resp IPCResponse
	switch req.Action {
	case "status":
		resp = IPCResponse{OK: true, Status: d.getStatus()}
	case "pause":
		d.mu.Lock()
		if d.session != nil {
			d.session.Discard()
			d.session = nil
			d.analyzer = nil
		}
		d.state = StatePausedManual
		if req.Duration != "" {
			if dur, err := time.ParseDuration(req.Duration); err == nil && dur > 0 {
				until := time.Now().Add(dur)
				d.pausedUntil = &until
				resp = IPCResponse{OK: true, Message: fmt.Sprintf("Pausado hasta %s", until.Format("15:04:05"))}
			} else {
				d.pausedUntil = nil
				resp = IPCResponse{OK: true, Message: "Pausado indefinidamente (usa 'acta resume')"}
			}
		} else {
			d.pausedUntil = nil
			resp = IPCResponse{OK: true, Message: "Pausado indefinidamente (usa 'acta resume')"}
		}
		d.mu.Unlock()
	case "resume":
		d.mu.Lock()
		d.pausedUntil = nil
		if d.state == StatePausedManual {
			d.state = StateWatching
		}
		d.mu.Unlock()
		resp = IPCResponse{OK: true, Message: "Vigilancia automática reanudada"}
	case "stop":
		d.finishRecording("detenido manualmente por usuario")
		resp = IPCResponse{OK: true, Message: "Grabación detenida y enviada a procesamiento"}
	default:
		resp = IPCResponse{OK: false, Message: "acción desconocida: " + req.Action}
	}

	_ = json.NewEncoder(conn).Encode(resp)
}

// SendIPC sends a control request to the local running daemon.
func SendIPC(req IPCRequest) (*IPCResponse, error) {
	conn, err := net.DialTimeout("unix", config.SocketPath(), 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("el demonio 'acta' no parece estar corriendo (%w)", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	var resp IPCResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
