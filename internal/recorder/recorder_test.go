// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package recorder

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoverOrphansSingleAndSessionFiles(t *testing.T) {
	spoolDir := t.TempDir()

	// 1. Valid unprocessed session-*.opus left from a crash
	existingSession := filepath.Join(spoolDir, "session-1001.opus")
	if err := os.WriteFile(existingSession, bytes.Repeat([]byte("A"), 2048), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Tiny/empty session file should be cleaned up
	tinySession := filepath.Join(spoolDir, "session-tiny.opus")
	if err := os.WriteFile(tinySession, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Empty rec-* dir should be removed
	emptyRec := filepath.Join(spoolDir, "rec-empty")
	if err := os.MkdirAll(emptyRec, 0o700); err != nil {
		t.Fatal(err)
	}

	// 4. Single valid segment in rec-* dir should be recovered and dir cleaned up
	singleRec := filepath.Join(spoolDir, "rec-single")
	if err := os.MkdirAll(singleRec, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(singleRec, "seg_000.opus"), bytes.Repeat([]byte("B"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}

	recovered, warnings := RecoverOrphans(spoolDir)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(recovered) != 2 {
		t.Fatalf("expected 2 recovered recordings, got %d: %+v", len(recovered), recovered)
	}
	if _, err := os.Stat(tinySession); !os.IsNotExist(err) {
		t.Fatalf("expected tiny session file to be deleted")
	}
	if _, err := os.Stat(emptyRec); !os.IsNotExist(err) {
		t.Fatalf("expected empty rec-* directory to be removed")
	}
	if _, err := os.Stat(singleRec); !os.IsNotExist(err) {
		t.Fatalf("expected recovered rec-single directory to be removed")
	}
	for _, r := range recovered {
		if _, err := os.Stat(r.AudioPath); err != nil {
			t.Errorf("recovered audio path missing: %s (%v)", r.AudioPath, err)
		}
	}
}

func TestRecoverOrphansMultiSegmentConcatAndCorruptGuard(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	spoolDir := t.TempDir()

	// Multi-segment valid opus dir
	multiRec := filepath.Join(spoolDir, "rec-multi")
	if err := os.MkdirAll(multiRec, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seg_000.opus", "seg_001.opus"} {
		outPath := filepath.Join(multiRec, name)
		cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5",
			"-ac", "2", "-c:a", "libopus", "-b:a", "48k", "-ar", "48000", outPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg fixture failed: %v: %s", err, string(out))
		}
	}

	// Corrupt multi-segment dir should stay intact and produce a warning (zero silent data loss)
	corruptRec := filepath.Join(spoolDir, "rec-corrupt")
	if err := os.MkdirAll(corruptRec, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"seg_000.opus", "seg_001.opus"} {
		if err := os.WriteFile(filepath.Join(corruptRec, name), bytes.Repeat([]byte("NOT_OPUS"), 200), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	recovered, warnings := RecoverOrphans(spoolDir)
	if len(recovered) != 1 {
		t.Fatalf("expected 1 recovered multi-segment recording, got %d: %+v", len(recovered), recovered)
	}
	if _, err := os.Stat(multiRec); !os.IsNotExist(err) {
		t.Fatalf("expected rec-multi to be removed after concat recovery")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "rec-corrupt") {
		t.Fatalf("expected 1 warning mentioning rec-corrupt, got: %v", warnings)
	}
	if _, err := os.Stat(corruptRec); err != nil {
		t.Fatalf("expected corrupt spool directory to remain intact for manual inspection: %v", err)
	}
}

func TestBuildSegmentArgsContract(t *testing.T) {
	args := buildSegmentArgs("mic.test", "sink.test.monitor", "/spool/seg_000.opus")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-f pulse -i mic.test",
		"-f pulse -i sink.test.monitor",
		"-filter_complex",
		"-map [st_file]",
		"-c:a libopus",
		"-b:a 48k",
		"-ar 48000",
		"/spool/seg_000.opus",
		"-map [st_pcm]",
		"-f s16le",
		"-ac 2",
		"-ar 16000",
		"pipe:1",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("buildSegmentArgs missing %q: %v", want, args)
		}
	}
	if strings.Contains(joined, "thread_queue_size") {
		t.Errorf("buildSegmentArgs must not reintroduce deprecated thread_queue_size: %v", args)
	}
}

func TestSessionFinishSingleSegmentDiscardAndStartedAt(t *testing.T) {
	spool := t.TempDir()
	workDir, err := os.MkdirTemp(spool, "rec-unit-")
	if err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(workDir, "seg_000.opus")
	payload := bytes.Repeat([]byte("O"), 4096)
	if err := os.WriteFile(seg, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-5 * time.Second)
	s := &Session{
		spoolDir: spool,
		workDir:  workDir,
		started:  started,
		segments: []string{seg},
	}
	if got := s.StartedAt(); !got.Equal(started) {
		t.Fatalf("StartedAt() = %v, want %v", got, started)
	}
	finalPath, dur, err := s.Finish()
	if err != nil {
		t.Fatalf("Finish(single segment) failed: %v", err)
	}
	if dur < 4*time.Second {
		t.Fatalf("Finish elapsed = %v, want ~5s", dur)
	}
	if filepath.Dir(finalPath) != spool || !strings.HasPrefix(filepath.Base(finalPath), "session-") || !strings.HasSuffix(finalPath, ".opus") {
		t.Fatalf("unexpected final path: %s", finalPath)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("Finish must remove workDir, stat err=%v", err)
	}
	data, err := os.ReadFile(finalPath)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("Finish did not preserve segment payload: err=%v len=%d", err, len(data))
	}

	work2, err := os.MkdirTemp(spool, "rec-unit-discard-")
	if err != nil {
		t.Fatal(err)
	}
	s2 := &Session{spoolDir: spool, workDir: work2, started: time.Now()}
	if s2.StartedAt().IsZero() {
		t.Fatal("StartedAt returned zero time")
	}
	s2.Discard()
	if _, err := os.Stat(work2); !os.IsNotExist(err) {
		t.Fatalf("Discard must remove workDir, stat err=%v", err)
	}
}

func TestSessionFinishNoValidSegmentsRemovesWorkDir(t *testing.T) {
	spool := t.TempDir()
	workDir, err := os.MkdirTemp(spool, "rec-unit-empty-")
	if err != nil {
		t.Fatal(err)
	}
	tiny := filepath.Join(workDir, "seg_000.opus")
	if err := os.WriteFile(tiny, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Session{spoolDir: spool, workDir: workDir, started: time.Now(), segments: []string{tiny}}
	if _, _, err := s.Finish(); err == nil || !strings.Contains(err.Error(), "no valid audio segments") {
		t.Fatalf("Finish(tiny) err = %v, want no valid audio segments", err)
	}
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Fatalf("Finish(tiny) must remove workDir, stat err=%v", err)
	}
}

func TestPauseSegmentStopsProcessViaStdin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	cmd := exec.Command("sh", "-c", "read line; exit 0")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	doneCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(doneCh)
	}()
	s := &Session{cmd: cmd, stdin: stdin, doneCh: doneCh, active: true}
	done := make(chan struct{})
	go func() {
		s.PauseSegment()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PauseSegment did not stop helper process promptly")
	}
	s.mu.Lock()
	active := s.active
	cmdRef := s.cmd
	s.mu.Unlock()
	if active || cmdRef != nil {
		t.Fatalf("stopCurrentSegment must clear active/cmd, active=%v cmd=%v", active, cmdRef)
	}
}

func TestStartSessionInDirFailsCleanlyWithoutFFmpeg(t *testing.T) {
	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	spoolDir := t.TempDir()
	if _, err := StartSessionInDir(spoolDir, nil); err == nil {
		t.Fatal("StartSessionInDir must fail when ffmpeg is not in PATH")
	}
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed StartSessionInDir leaked work dirs in spool: %+v", entries)
	}
}

func TestRecoverOrphansIgnoresFailedQuarantineDirectory(t *testing.T) {
	spool := t.TempDir()
	failedDir := filepath.Join(spool, "failed")
	if err := os.MkdirAll(failedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	quarantined := filepath.Join(failedDir, "session-dead.opus")
	if err := os.WriteFile(quarantined, bytes.Repeat([]byte("F"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, warnings := RecoverOrphans(spool)
	if len(recovered) != 0 || len(warnings) != 0 {
		t.Fatalf("failed quarantine dir must be ignored by RecoverOrphans; recovered=%+v warnings=%v", recovered, warnings)
	}
	if _, err := os.Stat(quarantined); err != nil {
		t.Fatalf("quarantined audio must remain preserved: %v", err)
	}
}
