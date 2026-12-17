// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package asr

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ouarIT/acta/internal/config"
)

func TestBuildCrispArgsAutoLanguageAndDiarization(t *testing.T) {
	cfg := config.DefaultLaptopConfig()
	cfg.ASRLanguage = "auto"
	cfg.ASRDiarize = true
	cfg.ASRDiarizeModelPath = "/models/Nemotron-3-Diarization.q8_0.gguf"

	args := buildCrispArgs(cfg, "/tmp/in.wav", "/tmp/out", true)

	assertContainsPair(t, args, "-l", "auto")
	assertContainsPair(t, args, "--lid-backend", "probe")
	assertContainsFlag(t, args, "--diarize")
	assertContainsPair(t, args, "--diarize-method", "sortformer")
	assertContainsPair(t, args, "--diarize-model", cfg.ASRDiarizeModelPath)
	assertNotContains(t, args, "--speaker-db")
	assertNotContains(t, args, "--enroll-speaker")

	// When diarize model path is empty, fall back to anonymous session-scoped --diarize-speakers.
	cfg.ASRDiarizeModelPath = ""
	argsFallback := buildCrispArgs(cfg, "/tmp/in.wav", "/tmp/out", true)
	assertContainsFlag(t, argsFallback, "--diarize-speakers")
	assertNotContains(t, argsFallback, "--diarize-method")
	assertNotContains(t, argsFallback, "--speaker-db")

	// Left channel (diarize=false) must never pass diarization flags even when cfg.ASRDiarize=true.
	argsLeft := buildCrispArgs(cfg, "/tmp/left.wav", "/tmp/out_left", false)
	assertNotContains(t, argsLeft, "--diarize")
	assertNotContains(t, argsLeft, "--diarize-speakers")
	assertNotContains(t, argsLeft, "--diarize-method")
}

func TestParseCrispJSONDiarizationAndAutoLang(t *testing.T) {
	raw := []byte(`{
		"crispasr": {
			"backend": "cohere_v2",
			"model": "cohere-transcribe-2-nano-q8_0.gguf",
			"language": "es",
			"language_detected": "es"
		},
		"transcription": [
			{"offsets": {"from": 1000, "to": 3000}, "speaker": "(speaker 2) ", "text": "Hola equipo"},
			{"offsets": {"from": 3500, "to": 6000}, "speaker": "(speaker 0) ", "text": "Buenos días"},
			{"offsets": {"from": 6500, "to": 9000}, "speaker": "(speaker 2) ", "text": "Revisemos el plan"},
			{"offsets": {"from": 9500, "to": 11000}, "speaker": "", "text": "Sin etiqueta"}
		]
	}`)

	// Spanish via summary_language="auto" + detected "es"
	segsES, detLang, err := parseCrispJSON(raw, "Interlocutores", true, "auto", "")
	if err != nil {
		t.Fatalf("parseCrispJSON failed: %v", err)
	}
	if detLang != "es" {
		t.Fatalf("detectedLang = %q, want 'es'", detLang)
	}
	wantSpeakersES := []string{"Hablante 1", "Hablante 2", "Hablante 1", "Interlocutores"}
	if len(segsES) != len(wantSpeakersES) {
		t.Fatalf("got %d segments, want %d", len(segsES), len(wantSpeakersES))
	}
	for i, want := range wantSpeakersES {
		if segsES[i].Speaker != want {
			t.Errorf("segment %d speaker = %q, want %q", i, segsES[i].Speaker, want)
		}
	}

	// English explicit summary_language="en"
	segsEN, _, err := parseCrispJSON(raw, "Participants", true, "en", "")
	if err != nil {
		t.Fatalf("parseCrispJSON EN failed: %v", err)
	}
	wantSpeakersEN := []string{"Speaker 1", "Speaker 2", "Speaker 1", "Participants"}
	for i, want := range wantSpeakersEN {
		if segsEN[i].Speaker != want {
			t.Errorf("EN segment %d speaker = %q, want %q", i, segsEN[i].Speaker, want)
		}
	}

	// Mono mode (defaultSpeaker="") leaves unlabeled segments with empty speaker
	segsMono, _, err := parseCrispJSON(raw, "", true, "en", "")
	if err != nil {
		t.Fatalf("parseCrispJSON mono failed: %v", err)
	}
	if segsMono[3].Speaker != "" {
		t.Errorf("mono unlabeled segment speaker = %q, want empty", segsMono[3].Speaker)
	}
}

func TestParseCrispJSONInlineSpeakerPrefixAndReportedLanguage(t *testing.T) {
	raw := []byte(`{
		"crispasr": {
			"backend": "cohere_v2",
			"model": "model.gguf",
			"language": "en"
		},
		"transcription": [
			{"offsets": {"from": 0, "to": 2000}, "text": "(Speaker 0) First utterance"},
			{"offsets": {"from": 2000, "to": 4000}, "text": "[speaker 1] Second utterance"}
		]
	}`)

	segs, detLang, err := parseCrispJSON(raw, "", true, "auto", "")
	if err != nil {
		t.Fatalf("parseCrispJSON failed: %v", err)
	}
	if detLang != "en" {
		t.Fatalf("detectedLang = %q, want 'en'", detLang)
	}
	if len(segs) != 2 {
		t.Fatalf("got %d segments, want 2", len(segs))
	}
	if segs[0].Speaker != "Speaker 1" || segs[0].Text != "First utterance" {
		t.Errorf("seg[0] = %+v", segs[0])
	}
	if segs[1].Speaker != "Speaker 2" || segs[1].Text != "Second utterance" {
		t.Errorf("seg[1] = %+v", segs[1])
	}
}

func TestTranscribeStereoLeftSelfRightDiarized(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "stereo.wav")
	// Generate a 1-second stereo WAV with audible sine wave on both L and R channels.
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=1",
		"-filter_complex", "[0:a][1:a]join=inputs=2:channel_layout=stereo[st]",
		"-map", "[st]", "-ar", "16000", "-c:a", "pcm_s16le", audioPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg fixture generation failed: %v: %s", err, string(out))
	}

	fakeModel := filepath.Join(dir, "asr.gguf")
	fakeDiar := filepath.Join(dir, "diar.gguf")
	if err := os.WriteFile(fakeModel, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeDiar, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Mock crispasr script that records args and emits different JSON for left vs right channel.
	fakeBin := filepath.Join(dir, "mock-crispasr")
	script := `#!/usr/bin/env bash
set -euo pipefail
OUTBASE=""
HAS_DIAR=0
HAS_PROBE=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    -of) OUTBASE="$2"; shift 2 ;;
    --diarize-method) HAS_DIAR=1; shift 2 ;;
    --lid-backend) [[ "$2" == "probe" ]] && HAS_PROBE=1; shift 2 ;;
    *) shift ;;
  esac
done
if [[ "$HAS_PROBE" -ne 1 ]]; then
  echo "missing --lid-backend probe" >&2
  exit 2
fi
if [[ "$OUTBASE" == *out_left ]]; then
  if [[ "$HAS_DIAR" -ne 0 ]]; then
    echo "left channel must not be diarized" >&2
    exit 3
  fi
  cat > "${OUTBASE}.json" <<'JSON'
{"crispasr":{"backend":"cohere_v2","model":"asr.gguf","language":"en"},"transcription":[{"offsets":{"from":500,"to":1500},"text":"Hello from mic"}]}
JSON
else
  if [[ "$HAS_DIAR" -ne 1 ]]; then
    echo "right channel must be diarized" >&2
    exit 4
  fi
  cat > "${OUTBASE}.json" <<'JSON'
{"crispasr":{"backend":"cohere_v2","model":"asr.gguf","language":"en"},"transcription":[{"offsets":{"from":2000,"to":3000},"speaker":"(speaker 0) ","text":"Hi from guest A"},{"offsets":{"from":3500,"to":4500},"speaker":"(speaker 1) ","text":"Hi from guest B"}]}
JSON
fi
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultLaptopConfig()
	cfg.ASRBinary = fakeBin
	cfg.ASRModelPath = fakeModel
	cfg.ASRDiarize = true
	cfg.ASRDiarizeModelPath = fakeDiar
	cfg.ASRLanguage = "auto"
	cfg.SummaryLanguage = "auto"

	res, err := Transcribe(context.Background(), cfg, audioPath, true)
	if err != nil {
		t.Fatalf("Transcribe failed: %v", err)
	}
	if res.Language != "en" {
		t.Fatalf("res.Language = %q, want 'en'", res.Language)
	}
	if len(res.Segments) != 3 {
		t.Fatalf("got %d segments, want 3: %+v", len(res.Segments), res.Segments)
	}
	if res.Segments[0].Speaker != "Me" || res.Segments[1].Speaker != "Speaker 1" || res.Segments[2].Speaker != "Speaker 2" {
		t.Fatalf("unexpected stereo diarized speakers: %+v", res.Segments)
	}
}

func TestTranscribeStereo_NoSpeechChannelDoesNotLoseSession(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "stereo.wav")
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=1",
		"-filter_complex", "[0:a][1:a]join=inputs=2:channel_layout=stereo[st]",
		"-map", "[st]", "-ar", "16000", "-c:a", "pcm_s16le", audioPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg fixture generation failed: %v: %s", err, string(out))
	}
	fakeModel := filepath.Join(dir, "asr.gguf")
	if err := os.WriteFile(fakeModel, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate CrispASR --vad behavior: exit 0 without creating JSON when a
	// channel has no detectable speech, while the other channel succeeds.
	fakeBin := filepath.Join(dir, "mock-crispasr")
	script := `#!/usr/bin/env bash
set -euo pipefail
OUTBASE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -of) OUTBASE="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [[ "$OUTBASE" == *"out_${NO_SPEECH_TAG}" ]]; then
  echo "crispasr: warning: no speech detected" >&2
  exit 0
fi
cat > "${OUTBASE}.json" <<'JSON'
{"crispasr":{"backend":"cohere_v2","model":"asr.gguf","language":"en"},"transcription":[{"offsets":{"from":0,"to":1000},"text":"Speech from audible channel"}]}
JSON
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultLaptopConfig()
	cfg.ASRBinary = fakeBin
	cfg.ASRModelPath = fakeModel
	cfg.ASRLanguage = "en"
	cfg.SummaryLanguage = "en"
	cfg.ASRVADEnabled = true

	for _, tc := range []struct {
		noSpeechTag string
		wantSpeaker string
	}{
		{noSpeechTag: "left", wantSpeaker: cfg.SpeakerRemote},
		{noSpeechTag: "right", wantSpeaker: cfg.SpeakerSelf},
	} {
		t.Run("no-speech-"+tc.noSpeechTag, func(t *testing.T) {
			t.Setenv("NO_SPEECH_TAG", tc.noSpeechTag)
			res, err := Transcribe(context.Background(), cfg, audioPath, true)
			if err != nil {
				t.Fatalf("Transcribe must not lose the session when one channel has no speech: %v", err)
			}
			if len(res.Segments) != 1 {
				t.Fatalf("got %d segments, want 1 from the audible channel: %+v", len(res.Segments), res.Segments)
			}
			if res.Segments[0].Speaker != tc.wantSpeaker || res.Segments[0].Text != "Speech from audible channel" {
				t.Fatalf("unexpected surviving segment: %+v", res.Segments[0])
			}
		})
	}

	// Mono no-speech (exit 0, no JSON) should also degrade to an empty result without error;
	// the pipeline still reports the explicit "transcript is empty" message.
	t.Setenv("NO_SPEECH_TAG", "mono")
	res, err := Transcribe(context.Background(), cfg, audioPath, false)
	if err != nil {
		t.Fatalf("mono no-speech should return empty result without error, got: %v", err)
	}
	if len(res.Segments) != 0 {
		t.Fatalf("expected 0 segments for mono no-speech, got %+v", res.Segments)
	}
}

func writeTestWAV(t *testing.T, path string, samples []int16) {
	t.Helper()
	dataSize := len(samples) * 2
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], 16000)
	binary.LittleEndian.PutUint32(buf[28:32], 32000)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(buf[44+i*2:46+i*2], uint16(sample))
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWavHasSignalStreaming(t *testing.T) {
	dir := t.TempDir()
	const threshold = -60.0

	loud := make([]int16, 200000)
	loud[100000] = 1000
	loudPath := filepath.Join(dir, "loud.wav")
	writeTestWAV(t, loudPath, loud)
	if !wavHasSignal(loudPath, threshold) {
		t.Fatal("expected loud sample above -60 dBFS to be detected")
	}

	quiet := make([]int16, 200000)
	for i := range quiet {
		quiet[i] = 10
	}
	quietPath := filepath.Join(dir, "quiet.wav")
	writeTestWAV(t, quietPath, quiet)
	if wavHasSignal(quietPath, threshold) {
		t.Fatal("expected all samples below -60 dBFS to report no signal")
	}

	shortPath := filepath.Join(dir, "short.wav")
	if err := os.WriteFile(shortPath, []byte("RIFFshort"), 0o600); err != nil {
		t.Fatal(err)
	}
	if wavHasSignal(shortPath, threshold) {
		t.Fatal("expected invalid/too-short WAV to report no signal")
	}
}

func assertContainsFlag(t *testing.T, args []string, flag string) {
	t.Helper()
	if !slices.Contains(args, flag) {
		t.Errorf("expected flag %q in %v", flag, args)
	}
}

func assertContainsPair(t *testing.T, args []string, k, v string) {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return
		}
	}
	t.Errorf("expected %q %q in %v", k, v, args)
}

func assertNotContains(t *testing.T, args []string, forbidden string) {
	t.Helper()
	for _, a := range args {
		if a == forbidden || strings.HasPrefix(a, forbidden+"=") {
			t.Errorf("unexpected forbidden flag %q in %v", forbidden, args)
		}
	}
}
