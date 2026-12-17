// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/asr"
	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/llm"
	"github.com/ouarIT/acta/internal/notify"
)

func TestRenderEnglishAndSpanishDocs(t *testing.T) {
	job := Job{StartedAt: time.Date(2026, 5, 1, 10, 30, 0, 0, time.UTC), AppName: "firefox"}
	res := &asr.Result{Model: "model.gguf", Backend: "cohere_v2", Language: "en", Duration: 2 * time.Minute}
	sum := &llm.Summary{
		Title:            "Architecture Sync",
		ExecutiveSummary: "Reviewed local pipeline.",
		ActionItems:      []string{"Ship v0.1.0"},
		TopicsDiscussed:  []string{"PipeWire capture"},
		Agreements:       []string{"Use English as primary language"},
		OpenQuestions:    []string{"Add more profiles?"},
		Participants:     []string{"Maintainer"},
		EndpointUsed:     "ollama-local",
		ModelUsed:        "llama3",
	}

	enCfg := config.DefaultLaptopConfig()
	enNames := resolveDocNames(enCfg.EffectiveSummaryLanguage())
	if enNames.transcript != "transcript.md" || enNames.minutes != "minutes.md" || enNames.audioBase != "recording" {
		t.Fatalf("unexpected English doc names: %+v", enNames)
	}
	enReadme := renderReadmeFile(job, res, sum, nil, enCfg, enNames)
	if !strings.Contains(enReadme, "## Session Details") || !strings.Contains(enReadme, "`minutes.md`") {
		t.Fatalf("unexpected English README:\n%s", enReadme)
	}
	enMinutes := renderMinutesFile(job, sum, nil, enNames)
	if !strings.Contains(enMinutes, "# Meeting Minutes & Action Items") || !strings.Contains(enMinutes, "- [ ] Ship v0.1.0") {
		t.Fatalf("unexpected English minutes:\n%s", enMinutes)
	}

	esCfg := config.DefaultLaptopConfig()
	_ = esCfg.ApplyLanguage("es")
	esNames := resolveDocNames(esCfg.EffectiveSummaryLanguage())
	if esNames.transcript != "transcripcion.md" || esNames.minutes != "acuerdos.md" || esNames.audioBase != "grabacion" {
		t.Fatalf("unexpected Spanish doc names: %+v", esNames)
	}
	esReadme := renderReadmeFile(job, res, sum, nil, esCfg, esNames)
	if !strings.Contains(esReadme, "## Datos de la sesión") || !strings.Contains(esReadme, "`acuerdos.md`") {
		t.Fatalf("unexpected Spanish README:\n%s", esReadme)
	}
	esMinutes := renderMinutesFile(job, sum, nil, esNames)
	if !strings.Contains(esMinutes, "# Acta de Acuerdos y Acciones") || !strings.Contains(esMinutes, "## 1. Acciones y tareas (Checklist)") {
		t.Fatalf("unexpected Spanish minutes:\n%s", esMinutes)
	}

	// When no LLM summary was produced, README should not list a non-existent minutes file.
	enNoSum := renderReadmeFile(job, res, nil, context.DeadlineExceeded, enCfg, enNames)
	if strings.Contains(enNoSum, "`minutes.md`") {
		t.Fatalf("expected README without LLM summary not to list minutes.md:\n%s", enNoSum)
	}
}

func TestArchiveAudioMonoAndStereo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}

	dir := t.TempDir()
	stereoSrc1 := filepath.Join(dir, "src1.opus")
	stereoSrc2 := filepath.Join(dir, "src2.opus")
	generateStereoOpus(t, stereoSrc1)
	generateStereoOpus(t, stereoSrc2)

	monoDst := filepath.Join(dir, "recording_mono.opus")
	if err := archiveAudio(context.Background(), stereoSrc1, monoDst, true); err != nil {
		t.Fatalf("archiveAudio(mono=true) failed: %v", err)
	}
	if _, err := os.Stat(stereoSrc1); !os.IsNotExist(err) {
		t.Fatalf("expected source file to be removed after mono archive")
	}
	if ch := probeAudioChannels(t, monoDst); ch != "1" {
		t.Fatalf("archived mono audio channels = %q, want '1'", ch)
	}

	stereoDst := filepath.Join(dir, "recording_stereo.opus")
	if err := archiveAudio(context.Background(), stereoSrc2, stereoDst, false); err != nil {
		t.Fatalf("archiveAudio(mono=false) failed: %v", err)
	}
	if ch := probeAudioChannels(t, stereoDst); ch != "2" {
		t.Fatalf("archived stereo audio channels = %q, want '2'", ch)
	}
}

func TestProcessNowNoEmptyMinutesAndAutoLanguage(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	dir := t.TempDir()
	fakeModel := filepath.Join(dir, "asr.gguf")
	if err := os.WriteFile(fakeModel, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}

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
cat > "${OUTBASE}.json" <<'JSON'
{"crispasr":{"backend":"cohere_v2","model":"asr.gguf","language":"es","language_detected":"es"},"transcription":[{"offsets":{"from":0,"to":2000},"speaker":"(speaker 0) ","text":"Hola desde la llamada"}]}
JSON
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	// Case 1: No LLM available -> transcripcion.md + README.md created, acuerdos.md NOT created.
	src1 := filepath.Join(dir, "call1.opus")
	generateStereoOpus(t, src1)

	cfg := config.DefaultLaptopConfig()
	cfg.OutputDir = filepath.Join(dir, "out1")
	cfg.ASRBinary = fakeBin
	cfg.ASRModelPath = fakeModel
	cfg.ASRLanguage = "auto"
	cfg.SummaryLanguage = "auto"
	cfg.KeepAudio = true
	cfg.ArchiveAudioMono = true
	cfg.LLMEndpoints = nil // force LLM unavailable

	w := NewWorker(cfg, notify.New(false))
	outDir, err := w.ProcessNow(context.Background(), Job{
		AudioPath:   src1,
		AppName:     "firefox",
		StartedAt:   time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC),
		StereoSplit: true,
		DeleteSrc:   true,
	})
	if err != nil {
		t.Fatalf("ProcessNow without LLM failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "transcripcion.md")); err != nil {
		t.Fatalf("expected transcripcion.md for auto-detected Spanish: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "README.md")); err != nil {
		t.Fatalf("expected README.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "acuerdos.md")); !os.IsNotExist(err) {
		t.Fatalf("expected NO empty acuerdos.md when LLM is unavailable")
	}
	if _, err := os.Stat(filepath.Join(outDir, "minutes.md")); !os.IsNotExist(err) {
		t.Fatalf("expected NO empty minutes.md when LLM is unavailable")
	}
	if _, err := os.Stat(filepath.Join(outDir, "audio", "grabacion.opus")); err != nil {
		t.Fatalf("expected archived mono audio/grabacion.opus: %v", err)
	}

	// Case 2: Run SummarizeFolder once a local LLM becomes available -> acuerdos.md IS created.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"mock-llm"}]}`))
		case "/v1/chat/completions":
			resp := map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"content": `{"slug":"llamada-prueba","title":"Llamada de prueba","executive_summary":"Resumen breve.","action_items":["Seguir plan"],"topics_discussed":["Prueba"],"agreements":["OK"],"open_questions":[],"participants":["Equipo"]}`,
					},
				}},
			}
			_ = json.NewEncoder(w).Encode(resp)
		}
	}))
	defer srv.Close()

	cfg.LLMEndpoints = []config.LLMEndpoint{{Name: "local", BaseURL: srv.URL + "/v1", Model: "auto"}}
	if err := SummarizeFolder(context.Background(), cfg, outDir); err != nil {
		t.Fatalf("SummarizeFolder failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "acuerdos.md")); err != nil {
		t.Fatalf("expected acuerdos.md after SummarizeFolder: %v", err)
	}
}

func TestReportCompletion_LogDoesNotClaimMinutesWithoutLLM(t *testing.T) {
	oldOut := log.Writer()
	oldFlags := log.Flags()
	defer func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	}()

	var buf bytes.Buffer
	log.SetOutput(&buf)
	w := NewWorker(config.DefaultLaptopConfig(), notify.New(false))

	w.reportCompletion(processResult{folder: "/tmp/session-no-llm", minutesGenerated: false})
	logNoLLM := buf.String()
	if strings.Contains(logNoLLM, "minutes ready") {
		t.Fatalf("log must not claim minutes ready without an LLM summary: %q", logNoLLM)
	}
	for _, want := range []string{"transcript ready", "minutes pending", "/tmp/session-no-llm"} {
		if !strings.Contains(logNoLLM, want) {
			t.Fatalf("log missing %q: %q", want, logNoLLM)
		}
	}

	buf.Reset()
	w.reportCompletion(processResult{folder: "/tmp/session-with-llm", minutesGenerated: true})
	logLLM := buf.String()
	if !strings.Contains(logLLM, "minutes ready") || strings.Contains(logLLM, "transcript ready") {
		t.Fatalf("log with generated minutes unexpected: %q", logLLM)
	}

	buf.Reset()
	w.reportCompletion(processResult{folder: "/tmp/session-no-speech", noSpeech: true})
	logNoSpeech := buf.String()
	if strings.Contains(logNoSpeech, "minutes ready") || !strings.Contains(logNoSpeech, "no detectable speech") {
		t.Fatalf("log for no-speech session unexpected: %q", logNoSpeech)
	}
}

func TestProcessNowNoSpeechCreatesFolderWithoutMinutes(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	fakeModel := filepath.Join(dir, "asr.gguf")
	if err := os.WriteFile(fakeModel, []byte("gguf"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "mock-crispasr")
	if err := os.WriteFile(fakeBin, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "silent.opus")
	generateStereoOpus(t, src)

	cfg := config.DefaultLaptopConfig()
	cfg.OutputDir = filepath.Join(dir, "out")
	cfg.ASRBinary = fakeBin
	cfg.ASRModelPath = fakeModel
	cfg.ASRLanguage = "en"
	cfg.SummaryLanguage = "en"
	cfg.ASRVADEnabled = true
	cfg.KeepAudio = true
	cfg.ArchiveAudioMono = true
	cfg.LLMEndpoints = nil

	w := NewWorker(cfg, notify.New(false))
	outDir, err := w.ProcessNow(context.Background(), Job{
		AudioPath:   src,
		AppName:     "firefox",
		StartedAt:   time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC),
		StereoSplit: true,
		DeleteSrc:   true,
	})
	if err != nil {
		t.Fatalf("ProcessNow no-speech should save a session folder, got error: %v", err)
	}
	transcript, err := os.ReadFile(filepath.Join(outDir, "transcript.md"))
	if err != nil {
		t.Fatalf("missing transcript placeholder for no-speech session: %v", err)
	}
	if !strings.Contains(string(transcript), "No detectable speech") {
		t.Fatalf("unexpected no-speech transcript:\n%s", transcript)
	}
	readme, err := os.ReadFile(filepath.Join(outDir, "README.md"))
	if err != nil {
		t.Fatalf("missing README.md for no-speech session: %v", err)
	}
	if !strings.Contains(string(readme), "Speech detected:") || !strings.Contains(string(readme), "Skipped") {
		t.Fatalf("README missing no-speech explanation:\n%s", readme)
	}
	if _, err := os.Stat(filepath.Join(outDir, "minutes.md")); !os.IsNotExist(err) {
		t.Fatalf("minutes.md must not be created for no-speech session")
	}
	if _, err := os.Stat(filepath.Join(outDir, "audio", "recording.opus")); err != nil {
		t.Fatalf("audio must be archived for no-speech session: %v", err)
	}
}

func TestQuarantineFailedAudioMovesOutOfSpool(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	spool := config.SpoolDir()
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(spool, "session-fail-1.opus")
	payload := []byte("failed-audio-payload")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	dst, err := quarantineFailedAudio(src)
	if err != nil {
		t.Fatalf("quarantineFailedAudio failed: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("failed audio must be moved out of active spool, original still exists")
	}
	data, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("quarantined audio not preserved at %s: err=%v data=%q", dst, err, data)
	}
	if filepath.Dir(dst) != filepath.Join(spool, "failed") {
		t.Fatalf("quarantined audio not placed in spool/failed: %s", dst)
	}
}

func TestWorkerStartQuarantinesFailedJobAndStopsRetrying(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	spool := config.SpoolDir()
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(spool, "session-fail-2.opus")
	if err := os.WriteFile(src, bytes.Repeat([]byte("A"), 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultLaptopConfig()
	cfg.OutputDir = filepath.Join(t.TempDir(), "out")
	cfg.ASRModelPath = filepath.Join(t.TempDir(), "missing.gguf") // forces processing failure
	w := NewWorker(cfg, notify.New(false))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	w.Enqueue(Job{AudioPath: src, AppName: "firefox", StartedAt: time.Now(), StereoSplit: true, DeleteSrc: true})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		inProgress, pending := w.QueueStatus()
		if inProgress == "" && pending == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("failed job audio still in active spool (would be retried each startup): err=%v", err)
	}
	quarantined := filepath.Join(spool, "failed", filepath.Base(src))
	if _, err := os.Stat(quarantined); err != nil {
		t.Fatalf("failed job audio not preserved in quarantine %s: %v", quarantined, err)
	}
}

func generateStereoOpus(t *testing.T, outPath string) {
	t.Helper()
	cmd := exec.Command("ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=660:duration=1",
		"-filter_complex", "[0:a][1:a]join=inputs=2:channel_layout=stereo[st]",
		"-map", "[st]", "-c:a", "libopus", "-b:a", "48k", "-ar", "48000", outPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generateStereoOpus failed: %v: %s", err, string(out))
	}
}

func probeAudioChannels(t *testing.T, path string) string {
	t.Helper()
	cmd := exec.Command("ffprobe", "-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=channels",
		"-of", "default=noprint_wrappers=1:nokey=1", path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffprobe failed: %v", err)
	}
	return strings.TrimSpace(string(out))
}
