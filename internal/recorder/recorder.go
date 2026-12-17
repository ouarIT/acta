// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package recorder

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/pipewire"
	"github.com/ouarIT/acta/internal/signal"
)

// OrphanRecording represents an interrupted recording recovered from the persistent spool.
type OrphanRecording struct {
	AudioPath string
	StartedAt time.Time
}

// Session manages a multi-segment stereo audio capture (Left=Mic, Right=Call Monitor)
// with live PCM signal monitoring and seamless device hot-swap support.
type Session struct {
	spoolDir string
	workDir  string
	analyzer *signal.Analyzer
	started  time.Time

	mu        sync.Mutex
	segments  []string
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	doneCh    chan struct{}
	micSource string
	sinkMon   string
	active    bool
}

// StartSession initializes a new stereo capture session using the persistent XDG spool directory.
func StartSession(analyzer *signal.Analyzer) (*Session, error) {
	return StartSessionInDir(config.SpoolDir(), analyzer)
}

// StartSessionInDir initializes a new stereo capture session inside the given spool directory.
func StartSessionInDir(spoolDir string, analyzer *signal.Analyzer) (*Session, error) {
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create spool directory %s: %w", spoolDir, err)
	}
	workDir, err := os.MkdirTemp(spoolDir, "rec-*")
	if err != nil {
		return nil, err
	}
	s := &Session{
		spoolDir: spoolDir,
		workDir:  workDir,
		analyzer: analyzer,
		started:  time.Now(),
	}
	if err := s.startSegment(); err != nil {
		_ = os.RemoveAll(workDir)
		return nil, err
	}
	return s, nil
}

func buildSegmentArgs(micSrc, sinkMon, segPath string) []string {
	filter := "[0:a]aresample=async=1:first_pts=0,pan=mono|c0=c0[l];" +
		"[1:a]aresample=async=1:first_pts=0,pan=mono|c0=c0[r];" +
		"[l][r]join=inputs=2:channel_layout=stereo[st];" +
		"[st]asplit=2[st_file][st_pcm]"

	return []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-f", "pulse", "-i", micSrc,
		"-f", "pulse", "-i", sinkMon,
		"-filter_complex", filter,
		"-map", "[st_file]", "-c:a", "libopus", "-b:a", "48k", "-ar", "48000", segPath,
		"-map", "[st_pcm]", "-f", "s16le", "-ac", "2", "-ar", "16000", "pipe:1",
	}
}

func (s *Session) startSegment() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	micSrc, sinkMon := pipewire.ResolvePulseDefaults()
	segIdx := len(s.segments)
	segPath := filepath.Join(s.workDir, fmt.Sprintf("seg_%03d.opus", segIdx))
	args := buildSegmentArgs(micSrc, sinkMon, segPath)

	cmd := exec.Command("ffmpeg", args...)
	cmd.Env = append(os.Environ(), "PULSE_PROP=application.name=acta-recorder")

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start ffmpeg: %w", err)
	}

	doneCh := make(chan struct{})
	s.cmd = cmd
	s.stdin = stdin
	s.doneCh = doneCh
	s.micSource = micSrc
	s.sinkMon = sinkMon
	s.segments = append(s.segments, segPath)
	s.active = true

	go func() {
		errOut, _ := io.ReadAll(stderr)
		if msg := strings.TrimSpace(string(errOut)); msg != "" {
			log.Printf("[recorder] ffmpeg stderr: %s", msg)
		}
	}()

	go func() {
		defer close(doneCh)
		buf := make([]byte, 8192)
		lastMuteCheck := time.Time{}
		muted := false
		for {
			n, rerr := stdout.Read(buf)
			if n > 0 && s.analyzer != nil {
				if time.Since(lastMuteCheck) >= 2*time.Second {
					muted = pipewire.IsDefaultSourceMuted()
					lastMuteCheck = time.Now()
				}
				s.analyzer.FeedPCM(buf[:n], muted)
			}
			if rerr != nil {
				break
			}
		}
		_ = cmd.Wait()
	}()

	log.Printf("[recorder] segment %03d started (L=%s | R=%s)", segIdx, micSrc, sinkMon)
	return nil
}

// RotateIfDevicesChanged seamlessly starts a new segment when the user switches headset/mic mid-call.
func (s *Session) RotateIfDevicesChanged() (bool, error) {
	micSrc, sinkMon := pipewire.ResolvePulseDefaults()
	s.mu.Lock()
	same := s.active && s.micSource == micSrc && s.sinkMon == sinkMon
	s.mu.Unlock()
	if same {
		return false, nil
	}
	log.Printf("[recorder] audio device change detected -> relinking (L=%s | R=%s)", micSrc, sinkMon)
	s.stopCurrentSegment()
	if err := s.startSegment(); err != nil {
		return true, err
	}
	return true, nil
}

// PauseSegment stops the active ffmpeg process cleanly during a reconnect grace window.
func (s *Session) PauseSegment() {
	s.stopCurrentSegment()
}

// ResumeSegment starts a fresh segment in the same session after a brief disconnect.
func (s *Session) ResumeSegment() error {
	return s.startSegment()
}

func (s *Session) stopCurrentSegment() {
	s.mu.Lock()
	cmd := s.cmd
	stdin := s.stdin
	doneCh := s.doneCh
	s.cmd = nil
	s.stdin = nil
	s.active = false
	s.mu.Unlock()

	if cmd == nil {
		return
	}
	if stdin != nil {
		_, _ = io.WriteString(stdin, "q\n")
		_ = stdin.Close()
	}
	select {
	case <-doneCh:
		return
	case <-time.After(3 * time.Second):
	}
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGINT)
	}
	select {
	case <-doneCh:
		return
	case <-time.After(2 * time.Second):
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	<-doneCh
}

// Finish closes the session, concatenates all valid segments into a single .opus file,
// and returns the final file path and total session wall-clock duration.
func (s *Session) Finish() (string, time.Duration, error) {
	s.stopCurrentSegment()
	elapsed := time.Since(s.started)

	s.mu.Lock()
	segs := append([]string(nil), s.segments...)
	s.mu.Unlock()

	var valid []string
	for _, p := range segs {
		if info, err := os.Stat(p); err == nil && info.Size() > 512 {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		_ = os.RemoveAll(s.workDir)
		return "", elapsed, fmt.Errorf("no valid audio segments were recorded")
	}

	spoolDir := s.spoolDir
	if spoolDir == "" {
		spoolDir = config.SpoolDir()
	}
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		_ = os.RemoveAll(s.workDir)
		return "", elapsed, err
	}

	finalPath := filepath.Join(spoolDir, fmt.Sprintf("session-%d.opus", time.Now().UnixNano()))
	if len(valid) == 1 {
		if err := copyOrMove(valid[0], finalPath); err != nil {
			_ = os.RemoveAll(s.workDir)
			return "", elapsed, err
		}
		_ = os.RemoveAll(s.workDir)
		return finalPath, elapsed, nil
	}

	if err := concatSegments(s.workDir, valid, finalPath); err != nil {
		_ = os.RemoveAll(s.workDir)
		return "", elapsed, err
	}
	_ = os.RemoveAll(s.workDir)
	return finalPath, elapsed, nil
}

func concatSegments(workDir string, valid []string, finalPath string) error {
	listPath := filepath.Join(workDir, "concat.txt")
	var listContent strings.Builder
	for _, p := range valid {
		fmt.Fprintf(&listContent, "file '%s'\n", strings.ReplaceAll(p, "'", "'\\''"))
	}
	if err := os.WriteFile(listPath, []byte(listContent.String()), 0o600); err != nil {
		return err
	}

	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", finalPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to concatenate segments (%w): %s", err, string(out))
	}
	return nil
}

// RecoverOrphans scans spoolDir for interrupted recordings (orphan rec-* segment dirs
// or unprocessed session-*.opus files) left behind by a crash or power loss.
// Empty/tiny residues are removed; recoverable segments are consolidated into session-*.opus files.
func RecoverOrphans(spoolDir string) (recovered []OrphanRecording, warnings []string) {
	entries, err := os.ReadDir(spoolDir)
	if err != nil {
		if !os.IsNotExist(err) {
			warnings = append(warnings, fmt.Sprintf("cannot inspect spool directory %s: %v", spoolDir, err))
		}
		return nil, warnings
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	for _, entry := range entries {
		name := entry.Name()
		fullPath := filepath.Join(spoolDir, name)

		if !entry.IsDir() && strings.HasPrefix(name, "session-") && strings.HasSuffix(name, ".opus") {
			info, err := entry.Info()
			if err != nil {
				continue
			}
			if info.Size() <= 512 {
				_ = os.Remove(fullPath)
				continue
			}
			recovered = append(recovered, OrphanRecording{
				AudioPath: fullPath,
				StartedAt: info.ModTime(),
			})
			continue
		}

		if entry.IsDir() && strings.HasPrefix(name, "rec-") {
			segEntries, err := os.ReadDir(fullPath)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("cannot read orphan spool directory %s: %v", fullPath, err))
				continue
			}
			sort.Slice(segEntries, func(i, j int) bool {
				return segEntries[i].Name() < segEntries[j].Name()
			})

			var valid []string
			var earliest time.Time
			for _, se := range segEntries {
				if se.IsDir() || !strings.HasPrefix(se.Name(), "seg_") || !strings.HasSuffix(se.Name(), ".opus") {
					continue
				}
				info, err := se.Info()
				if err != nil || info.Size() <= 512 {
					continue
				}
				valid = append(valid, filepath.Join(fullPath, se.Name()))
				if earliest.IsZero() || info.ModTime().Before(earliest) {
					earliest = info.ModTime()
				}
			}

			if len(valid) == 0 {
				_ = os.RemoveAll(fullPath)
				continue
			}
			if earliest.IsZero() {
				earliest = time.Now()
			}

			finalPath := filepath.Join(spoolDir, fmt.Sprintf("session-recovered-%d.opus", time.Now().UnixNano()))
			if len(valid) == 1 {
				if err := copyOrMove(valid[0], finalPath); err != nil {
					warnings = append(warnings, fmt.Sprintf("failed to recover orphan segment in %s: %v", fullPath, err))
					continue
				}
				_ = os.RemoveAll(fullPath)
				recovered = append(recovered, OrphanRecording{
					AudioPath: finalPath,
					StartedAt: earliest,
				})
				continue
			}

			if err := concatSegments(fullPath, valid, finalPath); err != nil {
				warnings = append(warnings, fmt.Sprintf("orphan segments left intact in %s (manual recovery needed): %v", fullPath, err))
				continue
			}
			_ = os.RemoveAll(fullPath)
			recovered = append(recovered, OrphanRecording{
				AudioPath: finalPath,
				StartedAt: earliest,
			})
		}
	}

	return recovered, warnings
}

// Discard stops recording and deletes all temporary audio files.
func (s *Session) Discard() {
	s.stopCurrentSegment()
	_ = os.RemoveAll(s.workDir)
}

// StartedAt returns when the session started.
func (s *Session) StartedAt() time.Time {
	return s.started
}

func copyOrMove(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
