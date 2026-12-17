// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>
//go:build integration

package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/notify"
)

// TestLivePipeline_RealFFmpegAndCrispASR runs ProcessNow end-to-end with real
// FFmpeg, real CrispASR, real mono archiving, and no LLM endpoint. Because the
// test input must contain real speech to produce a transcript, set
// ACTA_LIVE_AUDIO to a local speech recording (e.g. a short .opus/.wav file);
// the original file is copied and never modified or deleted.
func TestLivePipeline_RealFFmpegAndCrispASR(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("live integration test requires %s in PATH: %v", tool, err)
		}
	}

	audioIn := os.Getenv("ACTA_LIVE_AUDIO")
	if audioIn == "" {
		t.Skip("set ACTA_LIVE_AUDIO to a local speech recording to run the full real FFmpeg + CrispASR pipeline test")
	}
	if info, err := os.Stat(audioIn); err != nil {
		t.Skipf("ACTA_LIVE_AUDIO=%q not readable: %v", audioIn, err)
	} else if info.IsDir() || info.Size() == 0 {
		t.Skipf("ACTA_LIVE_AUDIO=%q must be a non-empty audio file", audioIn)
	}

	cfg := config.DefaultLaptopConfig()
	bin := os.Getenv("ACTA_ASR_BINARY")
	if bin == "" {
		bin = cfg.ASRBinary
	}
	resolvedBin, err := exec.LookPath(bin)
	if err != nil {
		t.Skipf("CrispASR binary %q not available in PATH; set ACTA_ASR_BINARY to run live pipeline test", bin)
	}
	model := os.Getenv("ACTA_ASR_MODEL")
	if model == "" {
		model = cfg.ASRModelPath
	}
	if _, err := os.Stat(model); err != nil {
		t.Skipf("CrispASR GGUF model not found at %s; set ACTA_ASR_MODEL to run live pipeline test", model)
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "call"+filepath.Ext(audioIn))
	rawAudio, err := os.ReadFile(audioIn)
	if err != nil {
		t.Fatalf("read ACTA_LIVE_AUDIO sample: %v", err)
	}
	if err := os.WriteFile(src, rawAudio, 0o600); err != nil {
		t.Fatalf("copy ACTA_LIVE_AUDIO sample: %v", err)
	}

	cfg.OutputDir = filepath.Join(dir, "out")
	cfg.ASRBinary = resolvedBin
	cfg.ASRModelPath = model
	cfg.ASRLanguage = "en"
	cfg.SummaryLanguage = "en"
	cfg.ASRVADEnabled = false
	cfg.ASRThreads = 2
	cfg.ASRGpuBackend = "auto"
	cfg.KeepAudio = true
	cfg.ArchiveAudioMono = true
	cfg.LLMEndpoints = nil

	w := NewWorker(cfg, notify.New(false))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	outDir, err := w.ProcessNow(ctx, Job{
		AudioPath:   src,
		AppName:     "live-test",
		StartedAt:   time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC),
		StereoSplit: true,
		DeleteSrc:   true,
	})
	if err != nil {
		t.Fatalf("live ProcessNow with real FFmpeg + CrispASR failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "transcript.md")); err != nil {
		t.Fatalf("missing transcript.md from live pipeline: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "README.md")); err != nil {
		t.Fatalf("missing README.md from live pipeline: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "minutes.md")); !os.IsNotExist(err) {
		t.Fatalf("minutes.md must not be created when no LLM is available")
	}
	audioOut := filepath.Join(outDir, "audio", "recording.opus")
	probe := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=channels", "-of", "default=noprint_wrappers=1:nokey=1", audioOut)
	out, err := probe.Output()
	if err != nil {
		t.Fatalf("ffprobe archived audio failed: %v", err)
	}
	if strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("archived audio channels = %q, want 1 (mono)", strings.TrimSpace(string(out)))
	}
}
