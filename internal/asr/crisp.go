// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package asr

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	NoSpeech bool
	Segments []Segment
}

type crispJSON struct {
	CrispASR struct {
		Backend          string `json:"backend"`
		Model            string `json:"model"`
		Language         string `json:"language"`
		LanguageDetected string `json:"language_detected"`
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
		Speaker string `json:"speaker"`
		Text    string `json:"text"`
	} `json:"transcription"`
}

var inlineSpeakerRe = regexp.MustCompile(`(?i)^\s*[\(\[]\s*(speaker[\s_-]*\d+)\s*[\)\]]\s*:?\s*`)

// errNoSpeech indicates CrispASR exited successfully but produced no JSON output
// because VAD found no speech in that channel (for example, a muted microphone).
var errNoSpeech = errors.New("crispasr reported no speech")

// Transcribe runs CrispASR (Cohere Transcribe 2 / Nano) on an audio/video file.
// When stereoSplit is true, Left channel is attributed to SpeakerSelf and Right channel to SpeakerRemote
// (or diarized Speaker 1/2 / Hablante 1/2 when cfg.ASRDiarize is true).
func Transcribe(ctx context.Context, cfg *config.Config, inputPath string, stereoSplit bool) (*Result, error) {
	started := time.Now()
	if _, err := os.Stat(inputPath); err != nil {
		return nil, fmt.Errorf("audio file not found: %w", err)
	}
	if _, err := os.Stat(cfg.ASRModelPath); err != nil {
		return nil, fmt.Errorf("ASR GGUF model not found at %s: %w", cfg.ASRModelPath, err)
	}
	if cfg.ASRDiarize && strings.TrimSpace(cfg.ASRDiarizeModelPath) != "" {
		if _, err := os.Stat(cfg.ASRDiarizeModelPath); err != nil {
			return nil, fmt.Errorf("ASR diarization GGUF model not found at %s: %w", cfg.ASRDiarizeModelPath, err)
		}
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

	summaryLang := config.NormalizeLanguageCode(cfg.SummaryLanguage)

	if stereoSplit {
		leftWav := filepath.Join(tmpDir, "left.wav")
		rightWav := filepath.Join(tmpDir, "right.wav")
		if err := splitStereoToMonoWAVs(ctx, inputPath, leftWav, rightWav); err != nil {
			return nil, fmt.Errorf("failed to split stereo channels: %w", err)
		}

		var all []Segment
		var leftSegs, rightSegs []Segment
		var leftLang, rightLang string

		if wavHasSignal(leftWav, -60.0) {
			segs, detLang, err := runCrispSingle(ctx, cfg, leftWav, tmpDir, "left", cfg.SpeakerSelf, false, summaryLang, "")
			if errors.Is(err, errNoSpeech) {
				log.Printf("[asr] left channel (%s): no speech detected; skipping channel", cfg.SpeakerSelf)
			} else if err != nil {
				return nil, fmt.Errorf("failed to transcribe left channel (%s): %w", cfg.SpeakerSelf, err)
			} else {
				leftSegs = segs
				leftLang = detLang
				all = append(all, segs...)
			}
		}
		if wavHasSignal(rightWav, -60.0) {
			segs, detLang, err := runCrispSingle(ctx, cfg, rightWav, tmpDir, "right", cfg.SpeakerRemote, cfg.ASRDiarize, summaryLang, leftLang)
			if errors.Is(err, errNoSpeech) {
				log.Printf("[asr] right channel (%s): no speech detected; skipping channel", cfg.SpeakerRemote)
			} else if err != nil {
				return nil, fmt.Errorf("failed to transcribe right channel (%s): %w", cfg.SpeakerRemote, err)
			} else {
				rightSegs = segs
				rightLang = detLang
				all = append(all, segs...)
			}
		}

		if det := chooseDetectedLanguage(leftLang, len(leftSegs), rightLang, len(rightSegs)); det != "" {
			res.Language = det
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
		segs, detLang, err := runCrispSingle(ctx, cfg, monoWav, tmpDir, "mono", "", cfg.ASRDiarize, summaryLang, "")
		if err != nil && !errors.Is(err, errNoSpeech) {
			return nil, err
		}
		if detLang != "" {
			res.Language = detLang
		}
		res.Segments = segs
	}

	res.Elapsed = time.Since(started)
	res.NoSpeech = len(res.Segments) == 0
	return res, nil
}

func buildCrispArgs(cfg *config.Config, wavPath, outBase string, diarize bool) []string {
	lang := strings.TrimSpace(cfg.ASRLanguage)
	if lang == "" {
		lang = "en"
	}
	args := []string{
		"-m", cfg.ASRModelPath,
		"--backend", cfg.ASRBackend,
		"-l", lang,
	}
	if strings.EqualFold(lang, "auto") {
		args = append(args, "--lid-backend", "probe")
	}
	args = append(args,
		"--transcript-mode", cfg.ASRMode,
		"--gpu-backend", cfg.ASRGpuBackend,
		"-t", strconv.Itoa(max(1, cfg.ASRThreads)),
		"-oj",
		"-of", outBase,
		"-f", wavPath,
	)
	if cfg.ASRVADEnabled {
		args = append(args, "--vad", "-vm", "auto", "-vmsd", "25")
	}
	if diarize {
		// Session-scoped local diarization only: never pass persistent biometric flags (--speaker-db).
		if modelPath := strings.TrimSpace(cfg.ASRDiarizeModelPath); modelPath != "" {
			args = append(args, "--diarize", "--diarize-method", "sortformer", "--diarize-model", modelPath)
		} else {
			args = append(args, "--diarize-speakers")
		}
	}
	return args
}

func runCrispSingle(ctx context.Context, cfg *config.Config, wavPath, tmpDir, tag, defaultSpeaker string, diarize bool, summaryLang, fallbackLang string) ([]Segment, string, error) {
	outBase := filepath.Join(tmpDir, "out_"+tag)
	args := buildCrispArgs(cfg, wavPath, outBase, diarize)

	bin := cfg.ASRBinary
	if bin == "" {
		bin = "crispasr"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, "", fmt.Errorf("crispasr failed (%w): %s", err, truncateTail(string(out), 600))
	}

	jsonPath := outBase + ".json"
	raw, err := os.ReadFile(jsonPath)
	if err != nil {
		if os.IsNotExist(err) {
			// With --vad enabled, CrispASR exits 0 and omits the JSON file when a
			// channel contains no detectable speech (e.g. a muted microphone).
			return nil, "", fmt.Errorf("%w (no JSON output at %s): %w", errNoSpeech, jsonPath, err)
		}
		return nil, "", fmt.Errorf("expected output %s could not be read: %w", jsonPath, err)
	}
	return parseCrispJSON(raw, defaultSpeaker, diarize, summaryLang, fallbackLang)
}

func parseCrispJSON(raw []byte, defaultSpeaker string, diarize bool, summaryLang, fallbackLang string) ([]Segment, string, error) {
	var parsed crispJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "", fmt.Errorf("failed to parse crispasr JSON output: %w", err)
	}

	detectedLang := extractDetectedLanguage(parsed.CrispASR.LanguageDetected, parsed.CrispASR.Language)
	effectiveLabelLang := resolveSpeakerLabelLanguage(summaryLang, detectedLang, fallbackLang)
	speakerPrefix := "Speaker"
	if effectiveLabelLang == "es" {
		speakerPrefix = "Hablante"
	}

	clusterMap := make(map[string]int)
	segs := make([]Segment, 0, len(parsed.Transcription))
	for _, item := range parsed.Transcription {
		txt := strings.TrimSpace(item.Text)
		rawSpeaker := strings.TrimSpace(item.Speaker)
		if diarize && rawSpeaker == "" {
			if m := inlineSpeakerRe.FindStringSubmatchIndex(txt); m != nil {
				rawSpeaker = txt[m[2]:m[3]]
				txt = strings.TrimSpace(txt[m[1]:])
			}
		}
		if txt == "" {
			continue
		}

		speaker := defaultSpeaker
		if diarize {
			if clusterKey := normalizeSpeakerCluster(rawSpeaker); clusterKey != "" {
				idx, ok := clusterMap[clusterKey]
				if !ok {
					idx = len(clusterMap) + 1
					clusterMap[clusterKey] = idx
				}
				speaker = fmt.Sprintf("%s %d", speakerPrefix, idx)
			}
		}

		segs = append(segs, Segment{
			StartMS: item.Offsets.From,
			EndMS:   item.Offsets.To,
			Speaker: speaker,
			Text:    txt,
		})
	}
	return segs, detectedLang, nil
}

func extractDetectedLanguage(detected, reported string) string {
	for _, candidate := range []string{detected, reported} {
		code := config.NormalizeLanguageCode(candidate)
		if code != "" && code != "auto" {
			return code
		}
	}
	return ""
}

func resolveSpeakerLabelLanguage(summaryLang, detectedLang, fallbackLang string) string {
	if s := config.NormalizeLanguageCode(summaryLang); s != "" && s != "auto" {
		return s
	}
	if d := config.NormalizeLanguageCode(detectedLang); d != "" && d != "auto" {
		return d
	}
	if f := config.NormalizeLanguageCode(fallbackLang); f != "" && f != "auto" {
		return f
	}
	return "en"
}

func chooseDetectedLanguage(leftLang string, leftCount int, rightLang string, rightCount int) string {
	if rightLang != "" && (rightCount >= leftCount || leftLang == "") {
		return rightLang
	}
	return leftLang
}

func normalizeSpeakerCluster(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimRight(s, ":")
	s = strings.TrimSpace(s)
	for (strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")")) ||
		(strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]")) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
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
	f, err := os.Open(wavPath)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= 44 {
		return false
	}
	if _, err := f.Seek(44, io.SeekStart); err != nil {
		return false
	}

	thresholdAmp := 32768.0 * math.Pow(10, thresholdDBFS/20.0)
	aboveThreshold := func(sample int16) bool {
		amp := math.Abs(float64(sample))
		return amp > 1 && amp >= thresholdAmp
	}

	buf := make([]byte, 64*1024)
	var carry byte
	hasCarry := false
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			data := buf[:n]
			if hasCarry {
				sample := int16(uint16(carry) | uint16(data[0])<<8)
				if aboveThreshold(sample) {
					return true
				}
				data = data[1:]
				hasCarry = false
			}
			limit := len(data) &^ 1
			for i := 0; i < limit; i += 2 {
				sample := int16(binary.LittleEndian.Uint16(data[i : i+2]))
				if aboveThreshold(sample) {
					return true
				}
			}
			if limit < len(data) {
				carry = data[limit]
				hasCarry = true
			}
		}
		if rerr != nil {
			break
		}
	}
	return false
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
