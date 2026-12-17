// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package asr

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ouarIT/acta/internal/config"
)

// Segment represents a single timestamped utterance in a meeting transcript.
type Segment struct {
	StartMS int    `json:"start_ms"`
	EndMS   int    `json:"end_ms"`
	Speaker string `json:"speaker,omitempty"`
	Text    string `json:"text"`
}

// Result holds the complete structured output of an ASR run.
type Result struct {
	Model    string
	Backend  string
	Language string
	Duration time.Duration
	Elapsed  time.Duration
	Stereo   bool
	Segments []Segment
}

type crispJSON struct {
	CrispASR struct {
		Backend  string `json:"backend"`
		Model    string `json:"model"`
		Language string `json:"language"`
	} `json:"crispasr"`
	Transcription []struct {
		Timestamps struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"timestamps"`
		Offsets struct {
			From int `json:"from"`
			To   int `json:"to"`
		} `json:"offsets"`
		Text string `json:"text"`
	} `json:"transcription"`
}

// Transcribe runs CrispASR (Cohere Transcribe 2 / Nano) on an audio/video file.
// When stereoSplit is true, Left channel is attributed to SpeakerSelf and Right channel to SpeakerRemote.
func Transcribe(ctx context.Context, cfg *config.Config, inputPath string, stereoSplit bool) (*Result, error) {
	started := time.Now()
	if _, err := os.Stat(inputPath); err != nil {
		return nil, fmt.Errorf("audio file not found: %w", err)
	}
	if _, err := os.Stat(cfg.ASRModelPath); err != nil {
		return nil, fmt.Errorf("ASR GGUF model not found at %s: %w", cfg.ASRModelPath, err)
	}

	tmpDir, err := os.MkdirTemp("", "acta-asr-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	dur := probeDuration(ctx, inputPath)
	res := &Result{
		Model:    filepath.Base(cfg.ASRModelPath),
		Backend:  cfg.ASRBackend,
		Language: cfg.ASRLanguage,
		Duration: dur,
		Stereo:   stereoSplit,
	}

	if stereoSplit {
		leftWav := filepath.Join(tmpDir, "left.wav")
		rightWav := filepath.Join(tmpDir, "right.wav")
		if err := splitStereoToMonoWAVs(ctx, inputPath, leftWav, rightWav); err != nil {
			return nil, fmt.Errorf("failed to split stereo channels: %w", err)
		}

		var all []Segment
		if wavHasSignal(leftWav, -60.0) {
			segs, err := runCrispSingle(ctx, cfg, leftWav, tmpDir, "left", cfg.SpeakerSelf)
			if err != nil {
				return nil, fmt.Errorf("failed to transcribe left channel (%s): %w", cfg.SpeakerSelf, err)
			}
			all = append(all, segs...)
		}
		if wavHasSignal(rightWav, -60.0) {
			segs, err := runCrispSingle(ctx, cfg, rightWav, tmpDir, "right", cfg.SpeakerRemote)
			if err != nil {
				return nil, fmt.Errorf("failed to transcribe right channel (%s): %w", cfg.SpeakerRemote, err)
			}
			all = append(all, segs...)
		}

		sort.SliceStable(all, func(i, j int) bool {
			if all[i].StartMS == all[j].StartMS {
				return all[i].EndMS < all[j].EndMS
			}
			return all[i].StartMS < all[j].StartMS
		})
		res.Segments = all
	} else {
		monoWav := filepath.Join(tmpDir, "mono.wav")
		if err := extractMonoWAV(ctx, inputPath, monoWav); err != nil {
			return nil, fmt.Errorf("failed to extract mono audio: %w", err)
		}
		segs, err := runCrispSingle(ctx, cfg, monoWav, tmpDir, "mono", "")
		if err != nil {
			return nil, err
		}
		res.Segments = segs
	}

	res.Elapsed = time.Since(started)
	return res, nil
}

func runCrispSingle(ctx context.Context, cfg *config.Config, wavPath, tmpDir, tag, speaker string) ([]Segment, error) {
	outBase := filepath.Join(tmpDir, "out_"+tag)
	args := []string{
		"-m", cfg.ASRModelPath,
		"--backend", cfg.ASRBackend,
		"-l", cfg.ASRLanguage,
		"--transcript-mode", cfg.ASRMode,
		"--gpu-backend", cfg.ASRGpuBackend,
		"-t", strconv.Itoa(max(1, cfg.ASRThreads)),
		"-oj",
		"-of", outBase,
		"-f", wavPath,
	}
	if cfg.ASRVADEnabled {
		args = append(args, "--vad", "-vm", "auto", "-vmsd", "25")
	}

	bin := cfg.ASRBinary
	if bin == "" {
		bin = "crispasr"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("crispasr failed (%w): %s", err, truncateTail(string(out), 600))
	}

	jsonPath := outBase + ".json"
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("expected output %s was not created: %w", jsonPath, err)
	}
	var parsed crispJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse crispasr JSON output: %w", err)
	}

	segs := make([]Segment, 0, len(parsed.Transcription))
	for _, item := range parsed.Transcription {
		txt := strings.TrimSpace(item.Text)
		if txt == "" {
			continue
		}
		segs = append(segs, Segment{
			StartMS: item.Offsets.From,
			EndMS:   item.Offsets.To,
			Speaker: speaker,
			Text:    txt,
		})
	}
	return segs, nil
}

func extractMonoWAV(ctx context.Context, inputPath, outWav string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", outWav)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(out))
	}
	return nil
}

func splitStereoToMonoWAVs(ctx context.Context, inputPath, leftWav, rightWav string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-i", inputPath, "-vn",
		"-filter_complex", "[0:a]channelsplit=channel_layout=stereo[L][R]",
		"-map", "[L]", "-ar", "16000", "-c:a", "pcm_s16le", leftWav,
		"-map", "[R]", "-ar", "16000", "-c:a", "pcm_s16le", rightWav,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, string(out))
	}
	return nil
}

func wavHasSignal(wavPath string, thresholdDBFS float64) bool {
	data, err := os.ReadFile(wavPath)
	if err != nil || len(data) <= 44 {
		return false
	}
	pcm := data[44:]
	var maxAbs float64
	for i := 0; i+1 < len(pcm); i += 2 {
		v := math.Abs(float64(int16(binary.LittleEndian.Uint16(pcm[i : i+2]))))
		if v > maxAbs {
			maxAbs = v
		}
	}
	if maxAbs <= 1 {
		return false
	}
	peakDB := 20.0 * math.Log10(maxAbs/32768.0)
	return peakDB >= thresholdDBFS
}

func probeDuration(ctx context.Context, inputPath string) time.Duration {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", inputPath)
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	sec, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return time.Duration(sec * float64(time.Second))
}

// FormatTimestamp renders milliseconds as [MM:SS] or [HH:MM:SS].
func FormatTimestamp(ms int) string {
	totalSec := ms / 1000
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

// RenderMarkdown formats the transcript as clean timestamped Markdown.
func (r *Result) RenderMarkdown() string {
	var b strings.Builder
	for _, seg := range r.Segments {
		ts := FormatTimestamp(seg.StartMS)
		if seg.Speaker != "" {
			fmt.Fprintf(&b, "**[%s] %s:** %s\n\n", ts, seg.Speaker, seg.Text)
		} else {
			fmt.Fprintf(&b, "**[%s]** %s\n\n", ts, seg.Text)
		}
	}
	return b.String()
}

func truncateTail(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}
