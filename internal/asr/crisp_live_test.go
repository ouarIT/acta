// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>
//go:build integration

package asr

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
)

func writeLiveWAV(t *testing.T, path string, stereo bool, seconds float64) {
	t.Helper()
	const sampleRate = 16000
	frames := int(float64(sampleRate) * seconds)
	channels := 1
	if stereo {
		channels = 2
	}
	dataSize := frames * channels * 2
	buf := make([]byte, 44+dataSize)

	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(buf[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))

	off := 44
	for i := 0; i < frames; i++ {
		left := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/sampleRate))
		binary.LittleEndian.PutUint16(buf[off:off+2], uint16(left))
		off += 2
		if stereo {
			right := int16(12000 * math.Sin(2*math.Pi*880*float64(i)/sampleRate))
			binary.LittleEndian.PutUint16(buf[off:off+2], uint16(right))
			off += 2
		}
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatalf("write live WAV fixture: %v", err)
	}
}

func liveCrispConfig(t *testing.T) *config.Config {
	t.Helper()
	bin := os.Getenv("ACTA_ASR_BINARY")
	if bin == "" {
		bin = "crispasr"
	}
	resolvedBin, err := exec.LookPath(bin)
	if err != nil {
		t.Skipf("CrispASR binary %q not available in PATH; install CrispASR or set ACTA_ASR_BINARY", bin)
	}
	model := os.Getenv("ACTA_ASR_MODEL")
	if model == "" {
		model = config.DefaultLaptopConfig().ASRModelPath
	}
	if info, err := os.Stat(model); err != nil {
		t.Skipf("CrispASR GGUF model not found at %s (set ACTA_ASR_MODEL to run the live ASR contract test)", model)
	} else if info.Size() == 0 {
		t.Skipf("CrispASR GGUF model at %s is empty", model)
	}

	cfg := config.DefaultLaptopConfig()
	cfg.ASRBinary = resolvedBin
	cfg.ASRModelPath = model
	cfg.ASRLanguage = "en"
	cfg.SummaryLanguage = "en"
	cfg.ASRMode = "clean"
	cfg.ASRThreads = 2
	cfg.ASRGpuBackend = "auto"
	cfg.ASRVADEnabled = false
	cfg.ASRDiarize = false
	return cfg
}

// TestLiveCrispASR_RealCLIAndJSONContract runs the installed CrispASR binary with
// the exact production argument builder and validates that the real JSON output
// matches the struct tags and offsets expected by parseCrispJSON.
func TestLiveCrispASR_RealCLIAndJSONContract(t *testing.T) {
	cfg := liveCrispConfig(t)
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "tone.wav")
	writeLiveWAV(t, wavPath, false, 0.5)
	outBase := filepath.Join(dir, "out")

	args := buildCrispArgs(cfg, wavPath, outBase, false)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.ASRBinary, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("real CrispASR rejected production args: %v\nargs=%v\noutput:\n%s", err, args, output)
	}

	raw, err := os.ReadFile(outBase + ".json")
	if err != nil {
		t.Fatalf("real CrispASR did not create expected JSON output %s.json: %v\noutput:\n%s", outBase, err, output)
	}

	var parsed crispJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("real CrispASR JSON does not match production crispJSON schema: %v\nraw:\n%s", err, raw)
	}
	if parsed.CrispASR.Backend == "" || parsed.CrispASR.Model == "" || parsed.CrispASR.Language == "" {
		t.Fatalf("real CrispASR JSON missing metadata fields expected by acta: %+v\nraw:\n%s", parsed.CrispASR, raw)
	}
	if len(parsed.Transcription) == 0 {
		t.Fatalf("real CrispASR JSON has no transcription entries (schema drift?):\n%s", raw)
	}
	first := parsed.Transcription[0]
	if first.Offsets.To <= first.Offsets.From {
		t.Fatalf("real CrispASR JSON offsets not decoded (from=%d to=%d):\n%s", first.Offsets.From, first.Offsets.To, raw)
	}

	segs, lang, err := parseCrispJSON(raw, "", false, "en", "")
	if err != nil {
		t.Fatalf("parseCrispJSON rejected real CrispASR JSON: %v", err)
	}
	if lang == "" {
		t.Fatalf("parseCrispJSON did not extract language from real JSON: %s", raw)
	}
	if len(segs) > len(parsed.Transcription) {
		t.Fatalf("parser produced %d segments from %d real entries", len(segs), len(parsed.Transcription))
	}
}

// TestLiveCrispASR_VADNoSpeechDoesNotFail reproduces the real CrispASR VAD
// behavior where a channel with no speech exits 0 without writing JSON.
func TestLiveCrispASR_VADNoSpeechDoesNotFail(t *testing.T) {
	cfg := liveCrispConfig(t)
	cfg.ASRVADEnabled = true
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "tone.wav")
	writeLiveWAV(t, wavPath, false, 0.5)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := Transcribe(ctx, cfg, wavPath, false)
	if err != nil {
		t.Fatalf("real CrispASR VAD no-speech must degrade to empty result, got error: %v", err)
	}
	if res == nil {
		t.Fatal("Transcribe returned nil result for VAD no-speech")
	}
}

// TestLiveCrispASR_TranscribeStereo runs the full production Transcribe path
// (FFmpeg channel splitting + real CrispASR) on a synthetic stereo recording.
func TestLiveCrispASR_TranscribeStereo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Fatalf("live integration test requires ffmpeg in PATH: %v", err)
	}
	cfg := liveCrispConfig(t)
	dir := t.TempDir()
	wavPath := filepath.Join(dir, "stereo.wav")
	writeLiveWAV(t, wavPath, true, 0.5)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := Transcribe(ctx, cfg, wavPath, true)
	if err != nil {
		t.Fatalf("real Transcribe(stereo) failed: %v", err)
	}
	if res.Model != filepath.Base(cfg.ASRModelPath) || res.Backend != cfg.ASRBackend || !res.Stereo {
		t.Fatalf("unexpected Transcribe result metadata: %+v", res)
	}
	if res.Duration <= 0 {
		t.Fatalf("expected positive audio duration probed by real ffprobe, got %v", res.Duration)
	}
}
