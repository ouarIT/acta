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
