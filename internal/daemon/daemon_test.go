// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package daemon

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/pipeline"
	"github.com/ouarIT/acta/internal/pipewire"
	"github.com/ouarIT/acta/internal/recorder"
	"github.com/ouarIT/acta/internal/signal"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type recordedNotif struct {
	level string
	key   string
	title string
	body  string
}

type fakeNotifier struct {
	mu     sync.Mutex
	events []recordedNotif
}

func (n *fakeNotifier) Info(key, title, body string, _ time.Duration) {
	n.mu.Lock()
	n.events = append(n.events, recordedNotif{level: "info", key: key, title: title, body: body})
	n.mu.Unlock()
}

func (n *fakeNotifier) Warn(key, title, body string, _ time.Duration) {
	n.mu.Lock()
	n.events = append(n.events, recordedNotif{level: "warn", key: key, title: title, body: body})
	n.mu.Unlock()
}

func (n *fakeNotifier) Done(title, body string) {
	n.mu.Lock()
	n.events = append(n.events, recordedNotif{level: "done", title: title, body: body})
	n.mu.Unlock()
}

func (n *fakeNotifier) countKey(key string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, e := range n.events {
		if e.key == key {
			c++
		}
	}
	return c
}

type fakeQueue struct {
	mu         sync.Mutex
	started    bool
	jobs       []pipeline.Job
	inProgress string
	pending    int
	enqueuedCh chan pipeline.Job
}

func newFakeQueue() *fakeQueue {
	return &fakeQueue{enqueuedCh: make(chan pipeline.Job, 64)}
}

func (q *fakeQueue) Start(_ context.Context) {
	q.mu.Lock()
	q.started = true
	q.mu.Unlock()
}

func (q *fakeQueue) Enqueue(job pipeline.Job) {
	q.mu.Lock()
	q.jobs = append(q.jobs, job)
	q.pending++
	q.mu.Unlock()
	select {
	case q.enqueuedCh <- job:
	default:
	}
}

func (q *fakeQueue) QueueStatus() (string, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.inProgress, q.pending
}

func (q *fakeQueue) snapshotJobs() []pipeline.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]pipeline.Job(nil), q.jobs...)
}

type fakeMonitor struct {
	mu   sync.RWMutex
	cur  pipewire.Snapshot
	push chan pipewire.Snapshot
}

func newFakeMonitor() *fakeMonitor {
	return &fakeMonitor{push: make(chan pipewire.Snapshot, 32)}
}

func (m *fakeMonitor) Run(ctx context.Context, onChange func(pipewire.Snapshot)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case snap := <-m.push:
			m.mu.Lock()
			m.cur = snap
			m.mu.Unlock()
			if onChange != nil {
				onChange(snap)
			}
		}
	}
}

func (m *fakeMonitor) Current() pipewire.Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cur
}

func (m *fakeMonitor) setCurrent(snap pipewire.Snapshot) {
	m.mu.Lock()
	m.cur = snap
	m.mu.Unlock()
}

type fakeSession struct {
	mu          sync.Mutex
	clock       *fakeClock
	startedAt   time.Time
	audioPath   string
	finishErr   error
	rotateErr   error
	rotateRet   bool
	resumeErr   error
	pauseCalls  int
	resumeCalls int
	rotateCalls int
	finishCalls int
	discarded   bool
	finished    bool
}

func newFakeSession(t testing.TB, dir string, clock *fakeClock, id int) *fakeSession {
	t.Helper()
	p := filepath.Join(dir, fmt.Sprintf("session-%d.opus", id))
	if err := os.WriteFile(p, []byte("fake-opus-audio-payload"), 0o600); err != nil {
		t.Fatalf("create fake audio file: %v", err)
	}
	return &fakeSession{
		clock:     clock,
		startedAt: clock.Now(),
		audioPath: p,
		rotateRet: true,
	}
}

func (s *fakeSession) RotateIfDevicesChanged() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotateCalls++
	if s.rotateErr != nil {
		return true, s.rotateErr
	}
	return s.rotateRet, nil
}

func (s *fakeSession) getRotateCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rotateCalls
}

func (s *fakeSession) PauseSegment() {
	s.mu.Lock()
	s.pauseCalls++
	s.mu.Unlock()
}

func (s *fakeSession) ResumeSegment() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resumeCalls++
	return s.resumeErr
}

func (s *fakeSession) Finish() (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishCalls++
	s.finished = true
	dur := s.clock.Now().Sub(s.startedAt)
	if s.finishErr != nil {
		_ = os.Remove(s.audioPath)
		return "", dur, s.finishErr
	}
	return s.audioPath, dur, nil
}

func (s *fakeSession) Discard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discarded = true
	_ = os.Remove(s.audioPath)
}

func (s *fakeSession) StartedAt() time.Time {
	return s.startedAt
}

type daemonHarness struct {
	t          testing.TB
	dir        string
	cfg        *config.Config
	clock      *fakeClock
	notif      *fakeNotifier
	queue      *fakeQueue
	monitor    *fakeMonitor
	daemon     *Daemon
	mu         sync.Mutex
	sessions   []*fakeSession
	startErr   error
	nextSessFn func(*fakeSession)
}

func newTestDaemon(t testing.TB) *daemonHarness {
	t.Helper()
	dir := t.TempDir()
	cfg := config.DefaultDesktopConfig()
	cfg.OutputDir = filepath.Join(dir, "out")
	cfg.DebounceStartSec = 5
	cfg.ReconnectGraceSec = 45
	cfg.MinDurationSec = 60
	cfg.MicZeroAlertSec = 4
	cfg.RemoteZeroAlertSec = 6
	cfg.AsymmetryAlertSec = 6
	cfg.DeadAirStopSec = 8

	h := &daemonHarness{
		t:       t,
		dir:     dir,
		cfg:     cfg,
		clock:   newFakeClock(),
		notif:   &fakeNotifier{},
		queue:   newFakeQueue(),
		monitor: newFakeMonitor(),
	}

	d := &Daemon{
		cfg:           cfg,
		notifier:      h.notif,
		monitor:       h.monitor,
		worker:        h.queue,
		now:           h.clock.Now,
		tickInterval:  10 * time.Millisecond,
		state:         StateWatching,
		deadAirStopCh: make(chan struct{}, 1),
		recoverSpool:  func(string) ([]recorder.OrphanRecording, []string) { return nil, nil },
	}
	d.startSession = func(_ *signal.Analyzer) (recordingSession, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.startErr != nil {
			return nil, h.startErr
		}
		sess := newFakeSession(t, dir, h.clock, len(h.sessions)+1)
		if h.nextSessFn != nil {
			h.nextSessFn(sess)
		}
		h.sessions = append(h.sessions, sess)
		return sess, nil
	}
	h.daemon = d
	return h
}

func makeStereoPCM(seconds, sampleRate int, ampL, ampR float64) []byte {
	totalFrames := seconds * sampleRate
	buf := make([]byte, totalFrames*4)
	for i := 0; i < totalFrames; i++ {
		s := math.Sin(2 * math.Pi * 440 * float64(i) / float64(sampleRate))
		l := int16(ampL * s * 32767.0)
		r := int16(ampR * s * 32767.0)
		binary.LittleEndian.PutUint16(buf[i*4:i*4+2], uint16(l))
		binary.LittleEndian.PutUint16(buf[i*4+2:i*4+4], uint16(r))
	}
	return buf
}

func TestDaemonFSM_DebounceExactBoundaryAndAbort(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	activeSnap := pipewire.Snapshot{
		CallActive:    true,
		ActiveApp:     "firefox",
		DefaultSink:   "sink0",
		DefaultSource: "mic0",
	}
	idleSnap := pipewire.Snapshot{
		CallActive:    false,
		DefaultSink:   "sink0",
		DefaultSource: "mic0",
	}

	// Brief browser mic probe (4.999999999s) MUST NOT start recording.
	h.daemon.handleTick(activeSnap)
	if h.daemon.state != StatePreValidation || h.daemon.activeApp != "firefox" {
		t.Fatalf("expected pre_validation for firefox, got state=%s app=%q", h.daemon.state, h.daemon.activeApp)
	}
	h.clock.Advance(5*time.Second - time.Nanosecond)
	h.daemon.handleTick(activeSnap)
	if h.daemon.state != StatePreValidation || len(h.sessions) != 0 {
		t.Fatalf("at DebounceStartSec-1ns must remain in pre_validation with 0 sessions; state=%s sessions=%d",
			h.daemon.state, len(h.sessions))
	}

	// Probe ends -> returns cleanly to watching with empty ActiveApp.
	h.daemon.handleTick(idleSnap)
	if h.daemon.state != StateWatching || h.daemon.activeApp != "" || len(h.sessions) != 0 {
		t.Fatalf("expected clean reset to watching after aborted probe, got state=%s app=%q sessions=%d",
			h.daemon.state, h.daemon.activeApp, len(h.sessions))
	}

	// Real call reaches exact DebounceStartSec (5.000s) -> starts recording (kills `>=` -> `>` mutant M3).
	h.daemon.handleTick(activeSnap)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(activeSnap)
	if h.daemon.state != StateRecording || len(h.sessions) != 1 {
		t.Fatalf("at exact DebounceStartSec expected StateRecording and 1 session; state=%s sessions=%d",
			h.daemon.state, len(h.sessions))
	}
	if h.notif.countKey("rec-start") != 1 || h.notif.countKey("preflight-mute") != 0 {
		t.Fatalf("expected 1 rec-start notification, got events=%+v", h.notif.events)
	}
}

func TestDaemonFSM_MutedMicPreflightWarning(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	mutedCall := pipewire.Snapshot{
		CallActive:    true,
		ActiveApp:     "zoom",
		DefaultSink:   "sink0",
		DefaultSource: "mic0",
		SourceMuted:   true,
	}
	h.daemon.handleTick(mutedCall)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(mutedCall)

	if h.daemon.state != StateRecording {
		t.Fatalf("expected StateRecording, got %s", h.daemon.state)
	}
	if h.notif.countKey("preflight-mute") != 1 || h.notif.countKey("rec-start") != 0 {
		t.Fatalf("expected preflight-mute warning instead of rec-start; events=%+v", h.notif.events)
	}
}

func TestDaemonFSM_StartSessionFailureRecoversCleanly(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)
	h.startErr = errors.New("ffmpeg spawn failed")

	snap := pipewire.Snapshot{CallActive: true, ActiveApp: "teams"}
	h.daemon.handleTick(snap)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(snap)

	if h.daemon.state != StateWatching || h.daemon.session != nil || h.daemon.analyzer != nil || h.daemon.activeApp != "" {
		t.Fatalf("failed start must cleanly reset to watching; state=%s app=%q sess=%v",
			h.daemon.state, h.daemon.activeApp, h.daemon.session)
	}
	if h.notif.countKey("rec-err") != 1 {
		t.Fatalf("expected 1 rec-err warning, got %+v", h.notif.events)
	}

	// Next attempt succeeds once ffmpeg recovers.
	h.startErr = nil
	h.daemon.handleTick(snap)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(snap)
	if h.daemon.state != StateRecording || len(h.sessions) != 1 {
		t.Fatalf("expected recovery to StateRecording, got state=%s sessions=%d", h.daemon.state, len(h.sessions))
	}
}

func TestDaemonFSM_ReconnectGracePausesAndResumesSameSession(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	active := pipewire.Snapshot{CallActive: true, ActiveApp: "meet", DefaultSink: "s1", DefaultSource: "m1"}
	inactive := pipewire.Snapshot{CallActive: false, DefaultSink: "s1", DefaultSource: "m1"}

	// Start recording
	h.daemon.handleTick(active)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(active)
	sess := h.sessions[0]

	// Record for 30s, then disconnect -> PauseSegment MUST be invoked (kills M4).
	h.clock.Advance(30 * time.Second)
	h.daemon.handleTick(inactive)
	if h.daemon.state != StateGracePause {
		t.Fatalf("expected StateGracePause, got %s", h.daemon.state)
	}
	if sess.pauseCalls != 1 {
		t.Fatalf("expected PauseSegment called once on entering grace_pause, got %d", sess.pauseCalls)
	}

	// Reconnect at ReconnectGraceSec - 1ns (44.999999999s) -> ResumeSegment MUST reuse SAME session.
	h.clock.Advance(45*time.Second - time.Nanosecond)
	h.daemon.handleTick(active)
	if h.daemon.state != StateRecording || len(h.sessions) != 1 || sess.resumeCalls != 1 {
		t.Fatalf("expected same session resumed within grace window; state=%s sessions=%d resumeCalls=%d",
			h.daemon.state, len(h.sessions), sess.resumeCalls)
	}
	if len(h.queue.snapshotJobs()) != 0 {
		t.Fatalf("must not enqueue prematurely during reconnect")
	}

	// Second disconnect lasts full ReconnectGraceSec (45.000s) -> finishes and enqueues.
	h.clock.Advance(20 * time.Second)
	h.daemon.handleTick(inactive)
	h.clock.Advance(45*time.Second - time.Nanosecond)
	h.daemon.handleTick(inactive)
	if h.daemon.state != StateGracePause || sess.finishCalls != 0 {
		t.Fatalf("at grace-1ns session must not finish yet; state=%s finishCalls=%d", h.daemon.state, sess.finishCalls)
	}

	h.clock.Advance(time.Nanosecond)
	h.daemon.handleTick(inactive)
	if h.daemon.state != StateWatching || sess.finishCalls != 1 {
		t.Fatalf("at exact ReconnectGraceSec expected StateWatching and Finish=1; state=%s finishCalls=%d",
			h.daemon.state, sess.finishCalls)
	}
	jobs := h.queue.snapshotJobs()
	if len(jobs) != 1 || jobs[0].AppName != "meet" || !jobs[0].StereoSplit || !jobs[0].DeleteSrc {
		t.Fatalf("unexpected enqueued jobs: %+v", jobs)
	}
}

func TestDaemonFSM_ReconnectResumeFailureEventuallySalvagesSession(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	active := pipewire.Snapshot{CallActive: true, ActiveApp: "firefox"}
	inactive := pipewire.Snapshot{CallActive: false}

	h.daemon.handleTick(active)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(active)
	sess := h.sessions[0]
	sess.resumeErr = errors.New("pulse device busy")

	h.clock.Advance(40 * time.Second)
	h.daemon.handleTick(inactive)

	// Reconnect attempt fails -> stays in grace_pause without dropping existing segments.
	h.clock.Advance(10 * time.Second)
	h.daemon.handleTick(active)
	if h.daemon.state != StateGracePause || sess.resumeCalls != 1 || sess.finishCalls != 0 {
		t.Fatalf("resume error should stay in grace_pause; state=%s resume=%d finish=%d",
			h.daemon.state, sess.resumeCalls, sess.finishCalls)
	}

	// Once grace expires (total >= 45s), Finish() salvages pre-disconnect recording (>= 60s total).
	h.clock.Advance(35 * time.Second)
	h.daemon.handleTick(active)
	if h.daemon.state != StateWatching || sess.finishCalls != 1 || len(h.queue.snapshotJobs()) != 1 {
		t.Fatalf("expected salvaged recording enqueued on grace expiry; state=%s finish=%d jobs=%d",
			h.daemon.state, sess.finishCalls, len(h.queue.snapshotJobs()))
	}
}

func TestDaemonFSM_ShortSessionDiscardedAndCleanedExactBoundary(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	active := pipewire.Snapshot{CallActive: true, ActiveApp: "slack"}

	// Case 1: duration = MinDurationSec - 1ns (59.999999999s) -> discarded and file deleted from disk! (kills M5)
	h.daemon.handleTick(active)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(active)
	shortSess := h.sessions[0]

	h.clock.Advance(60*time.Second - time.Nanosecond)
	h.daemon.finishRecording("manual stop")
	if len(h.queue.snapshotJobs()) != 0 {
		t.Fatalf("short session (<MinDurationSec) must NOT be enqueued, got %d jobs", len(h.queue.snapshotJobs()))
	}
	if _, err := os.Stat(shortSess.audioPath); !os.IsNotExist(err) {
		t.Fatalf("short session audio file %s must be removed from disk, stat err=%v", shortSess.audioPath, err)
	}

	// Case 2: duration = exact MinDurationSec (60.000s) -> preserved and enqueued! (kills `<` -> `<=` mutant M5)
	h.daemon.handleTick(active)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(active)
	okSess := h.sessions[1]

	h.clock.Advance(60 * time.Second)
	h.daemon.finishRecording("manual stop")
	jobs := h.queue.snapshotJobs()
	if len(jobs) != 1 || jobs[0].AudioPath != okSess.audioPath {
		t.Fatalf("exact MinDurationSec session must be enqueued, got jobs=%+v", jobs)
	}
	if _, err := os.Stat(okSess.audioPath); err != nil {
		t.Fatalf("enqueued session audio file must still exist on disk: %v", err)
	}
}

func TestDaemonFSM_DeviceHotSwapRetriesAfterTransientError(t *testing.T) {
	t.Parallel()
	h := newTestDaemon(t)

	snap1 := pipewire.Snapshot{CallActive: true, ActiveApp: "zoom", DefaultSink: "pci-sink", DefaultSource: "pci-mic"}
	h.daemon.handleTick(snap1)
	h.clock.Advance(5 * time.Second)
	h.daemon.handleTick(snap1)
	sess := h.sessions[0]

	// User plugs in USB headset, but PipeWire isn't ready on first tick (B4 regression).
	sess.rotateErr = errors.New("device initializing")
	snapUSB := pipewire.Snapshot{CallActive: true, ActiveApp: "zoom", DefaultSink: "usb-sink", DefaultSource: "usb-mic"}
	h.daemon.handleTick(snapUSB)
	if sess.rotateCalls != 1 || h.notif.countKey("device-swap") != 0 {
		t.Fatalf("expected 1 failed rotate attempt and 0 device-swap notifs; calls=%d notifs=%d",
			sess.rotateCalls, h.notif.countKey("device-swap"))
	}

	// Next tick with same USB device MUST retry relinking and succeed.
	sess.rotateErr = nil
	h.daemon.handleTick(snapUSB)
	if sess.rotateCalls != 2 || h.notif.countKey("device-swap") != 1 {
		t.Fatalf("expected retry on next tick to succeed; rotateCalls=%d notifs=%d",
			sess.rotateCalls, h.notif.countKey("device-swap"))
	}

	// Subsequent tick with unchanged USB device must NOT rotate again.
	h.daemon.handleTick(snapUSB)
	if sess.rotateCalls != 2 {
		t.Fatalf("unchanged device must not trigger extra rotation, got rotateCalls=%d", sess.rotateCalls)
	}
}

func TestDaemonFSM_SignalAnalyzerAlertsAndDeadAirAutoStop(t *testing.T) {
	// Real UNIX socket dir (kept short for Linux sun_path limit).
	sockDir, err := os.MkdirTemp("", "acta-da-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("XDG_RUNTIME_DIR", sockDir)

	h := newTestDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		runErr <- h.daemon.Run(ctx)
	}()

	// Wait until IPC socket is listening (proves Run initialized).
	sockPath := config.SocketPath()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	active := pipewire.Snapshot{CallActive: true, ActiveApp: "firefox", DefaultSink: "s1", DefaultSource: "m1"}
	h.monitor.push <- active

	// Wait for PreValidation then advance past DebounceStartSec.
	waitState(t, h.daemon, StatePreValidation)
	h.clock.Advance(5 * time.Second)
	h.monitor.push <- active
	waitState(t, h.daemon, StateRecording)

	// Advance clock past MinDurationSec so auto-stop enqueues the recording.
	h.clock.Advance(70 * time.Second)

	h.daemon.mu.Lock()
	analyzer := h.daemon.analyzer
	h.daemon.mu.Unlock()
	if analyzer == nil {
		t.Fatal("expected active signal.Analyzer while recording")
	}

	// Feed 6s of dead mic + active remote audio -> AlertMicDead + AlertAsymmetry (calls RotateIfDevicesChanged without deadlock!).
	analyzer.FeedPCM(makeStereoPCM(6, 16000, 0.0, 0.2), false)

	// Wait briefly for asynchronous alert callbacks to complete.
	var rotated atomic.Bool
	for i := 0; i < 200; i++ {
		h.mu.Lock()
		sess := h.sessions[0]
		h.mu.Unlock()
		if sess.getRotateCalls() >= 1 && h.notif.countKey("sig-mic-dead") >= 1 && h.notif.countKey("sig-asymmetry") >= 1 {
			rotated.Store(true)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !rotated.Load() {
		t.Fatalf("expected AlertMicDead + AlertAsymmetry rotation; notifs=%+v", h.notif.events)
	}

	// Feed 8s of total silence -> AlertDeadAirTimeout -> deadAirStopCh stops recording and enqueues job!
	analyzer.FeedPCM(makeStereoPCM(8, 16000, 0.0, 0.0), false)

	select {
	case job := <-h.queue.enqueuedCh:
		if job.AppName != "firefox" {
			t.Fatalf("unexpected auto-stopped job: %+v", job)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for dead-air auto-stop job; state=%s notifs=%+v", h.daemon.state, h.notif.events)
	}

	waitState(t, h.daemon, StateWatching)
	cancel()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not stop on context cancellation")
	}
}

func TestDaemonRun_GracefulShutdownFinishesActiveSession(t *testing.T) {
	sockDir, err := os.MkdirTemp("", "acta-sd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	t.Setenv("XDG_RUNTIME_DIR", sockDir)

	h := newTestDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())

	runErr := make(chan error, 1)
	go func() { runErr <- h.daemon.Run(ctx) }()

	active := pipewire.Snapshot{CallActive: true, ActiveApp: "teams"}
	h.monitor.push <- active
	waitState(t, h.daemon, StatePreValidation)

	h.clock.Advance(5 * time.Second)
	h.monitor.push <- active
	waitState(t, h.daemon, StateRecording)

	h.clock.Advance(90 * time.Second)
	cancel()

	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned unexpected error on shutdown: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not exit after cancel")
	}

	jobs := h.queue.snapshotJobs()
	if len(jobs) != 1 || jobs[0].AppName != "teams" {
		t.Fatalf("expected active session finished and queued on shutdown, got jobs=%+v", jobs)
	}
}

func TestDaemon_RecoverSpoolOrphans(t *testing.T) {
	t.Parallel()

	// Case 1: clean spool -> 0 jobs, 0 alerts
	h1 := newTestDaemon(t)
	h1.daemon.recoverSpoolOrphans()
	if len(h1.queue.snapshotJobs()) != 0 || len(h1.notif.events) != 0 {
		t.Fatalf("clean spool should emit nothing; jobs=%d events=%+v", len(h1.queue.snapshotJobs()), h1.notif.events)
	}

	// Case 2: warnings only (unrecoverable corrupt dir) -> spool-warn notification, 0 jobs
	h2 := newTestDaemon(t)
	h2.daemon.recoverSpool = func(string) ([]recorder.OrphanRecording, []string) {
		return nil, []string{"corrupt rec-123"}
	}
	h2.daemon.recoverSpoolOrphans()
	if len(h2.queue.snapshotJobs()) != 0 || h2.notif.countKey("spool-warn") != 1 {
		t.Fatalf("warnings-only should warn without enqueuing; jobs=%d events=%+v",
			len(h2.queue.snapshotJobs()), h2.notif.events)
	}

	// Case 3: recovered recordings -> queued with AppName="recovered" + spool-recover alert
	h3 := newTestDaemon(t)
	started := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	h3.daemon.recoverSpool = func(string) ([]recorder.OrphanRecording, []string) {
		return []recorder.OrphanRecording{{AudioPath: "/spool/session-1.opus", StartedAt: started}}, nil
	}
	h3.daemon.recoverSpoolOrphans()
	jobs := h3.queue.snapshotJobs()
	if len(jobs) != 1 || jobs[0].AppName != "recovered" || !jobs[0].StereoSplit || !jobs[0].DeleteSrc ||
		!jobs[0].StartedAt.Equal(started) || h3.notif.countKey("spool-recover") != 1 {
		t.Fatalf("unexpected recovery result: jobs=%+v events=%+v", jobs, h3.notif.events)
	}
}

func waitState(t *testing.T, d *Daemon, want State) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		got := d.state
		d.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	d.mu.Lock()
	got := d.state
	d.mu.Unlock()
	t.Fatalf("timed out waiting for daemon state %q (current=%q)", want, got)
}
