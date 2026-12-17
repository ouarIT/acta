// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipeline

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ouarIT/acta/internal/asr"
	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/llm"
	"github.com/ouarIT/acta/internal/notify"
)

// Job represents a completed audio recording waiting for offline post-processing.
type Job struct {
	AudioPath   string
	AppName     string
	CustomName  string
	StartedAt   time.Time
	StereoSplit bool
	DeleteSrc   bool // true for temporary daemon recordings; false for `acta import`
}

// Worker processes post-session jobs sequentially (1 at a time) so RAM stays low.
type Worker struct {
	cfg      *config.Config
	notifier *notify.Notifier
	queue    chan Job

	mu         sync.Mutex
	inProgress string
	pending    int
}

func NewWorker(cfg *config.Config, notifier *notify.Notifier) *Worker {
	return &Worker{
		cfg:      cfg,
		notifier: notifier,
		queue:    make(chan Job, 32),
	}
}

// Start runs the sequential background worker loop until ctx is canceled.
func (w *Worker) Start(ctx context.Context) {
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-w.queue:
				w.setProcessing(filepath.Base(job.AudioPath), -1)
				res, err := w.processNow(ctx, job)
				if err != nil {
					log.Printf("[pipeline] failed to process %s: %v", job.AudioPath, err)
					body := err.Error()
					if job.DeleteSrc && ctx.Err() == nil {
						if dst, qerr := quarantineFailedAudio(job.AudioPath); qerr != nil {
							log.Printf("[pipeline] warning: could not quarantine failed audio %s: %v", job.AudioPath, qerr)
						} else {
							log.Printf("[pipeline] failed audio preserved at %s (will not be auto-retried)", dst)
							body += " (audio preserved at " + dst + ")"
						}
					}
					w.notifier.Warn("pipeline-err", "Failed to process meeting", body, 0)
				} else {
					w.reportCompletion(res)
				}
				w.setProcessing("", 0)
			}
		}
	}()
}

// Enqueue adds a recording job to the sequential background queue.
func (w *Worker) Enqueue(job Job) {
	w.mu.Lock()
	w.pending++
	w.mu.Unlock()
	w.queue <- job
}

func (w *Worker) setProcessing(name string, deltaPending int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.inProgress = name
	w.pending += deltaPending
	if w.pending < 0 {
		w.pending = 0
	}
}

// QueueStatus returns the currently processing job name and pending queue length.
func (w *Worker) QueueStatus() (string, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inProgress, w.pending
}

type docNames struct {
	transcript string
	minutes    string
	audioBase  string
	isSpanish  bool
}

func resolveDocNames(lang string) docNames {
	if strings.EqualFold(strings.TrimSpace(lang), "es") {
		return docNames{
			transcript: "transcripcion.md",
			minutes:    "acuerdos.md",
			audioBase:  "grabacion",
			isSpanish:  true,
		}
	}
	return docNames{
		transcript: "transcript.md",
		minutes:    "minutes.md",
		audioBase:  "recording",
		isSpanish:  false,
	}
}

type processResult struct {
	folder           string
	minutesGenerated bool
	noSpeech         bool
}

func (w *Worker) reportCompletion(res processResult) {
	if res.minutesGenerated {
		log.Printf("[pipeline] minutes ready in %s", res.folder)
		w.notifier.Done("Meeting minutes ready", "Saved to "+res.folder)
		return
	}
	if res.noSpeech {
		log.Printf("[pipeline] session saved in %s (no detectable speech; minutes skipped)", res.folder)
		w.notifier.Done("Session saved (no speech detected)", "Saved to "+res.folder)
		return
	}
	log.Printf("[pipeline] transcript ready in %s (minutes pending: no local LLM responded)", res.folder)
	w.notifier.Done("Transcript ready", "Saved to "+res.folder)
}

// quarantineFailedAudio moves an unprocessable daemon/job recording into spool/failed
// so RecoverOrphans does not retry it forever on every daemon startup.
func quarantineFailedAudio(audioPath string) (string, error) {
	if strings.TrimSpace(audioPath) == "" {
		return "", fmt.Errorf("empty audio path")
	}
	if _, err := os.Stat(audioPath); err != nil {
		return "", err
	}
	failedDir := filepath.Join(config.SpoolDir(), "failed")
	if err := os.MkdirAll(failedDir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(failedDir, filepath.Base(audioPath))
	if _, err := os.Stat(dst); err == nil {
		dst = filepath.Join(failedDir, fmt.Sprintf("failed-%d-%s", time.Now().UnixNano(), filepath.Base(audioPath)))
	}
	if err := moveFile(audioPath, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// ProcessNow runs ASR -> LLM -> Markdown folder generation synchronously.
func (w *Worker) ProcessNow(ctx context.Context, job Job) (string, error) {
	res, err := w.processNow(ctx, job)
	return res.folder, err
}

func (w *Worker) processNow(ctx context.Context, job Job) (processResult, error) {
	if job.StartedAt.IsZero() {
		job.StartedAt = time.Now()
	}
	log.Printf("[pipeline] transcribing %s (stereo_split=%v)...", job.AudioPath, job.StereoSplit)
	asrRes, err := asr.Transcribe(ctx, w.cfg, job.AudioPath, job.StereoSplit)
	if err != nil {
		return processResult{}, err
	}
	resolvedLang := w.cfg.ResolveSummaryLanguage(asrRes.Language)
	transcriptBody := asrRes.RenderMarkdown()
	noSpeech := asrRes.NoSpeech || strings.TrimSpace(transcriptBody) == ""
	asrRes.NoSpeech = noSpeech

	var sum *llm.Summary
	var llmErr error
	if noSpeech {
		log.Printf("[pipeline] no detectable speech in %s; saving session folder without minutes", job.AudioPath)
		transcriptBody = noSpeechTranscriptNote(resolvedLang)
	} else {
		log.Printf("[pipeline] transcript ready (%d segments in %s, lang=%s). Attempting local LLM minutes summary...",
			len(asrRes.Segments), asrRes.Elapsed.Round(time.Millisecond), resolvedLang)
		sum, llmErr = llm.SummarizeWithLanguage(ctx, w.cfg, transcriptBody, resolvedLang)
		if llmErr != nil {
			log.Printf("[pipeline] warning: local LLM unavailable (%v). Full transcript will still be saved.", llmErr)
		}
	}

	names := resolveDocNames(resolvedLang)

	slug := "session"
	if names.isSpanish {
		slug = "sesion"
	}
	if job.CustomName != "" {
		slug = llm.SanitizeSlug(job.CustomName)
	} else if sum != nil && sum.Slug != "" {
		slug = sum.Slug
	} else if job.AppName != "" {
		slug = llm.SanitizeSlug(job.AppName)
	}

	folderName := fmt.Sprintf("%s_%s", job.StartedAt.Format("2006-01-02_15-04"), slug)
	outDir := filepath.Join(w.cfg.OutputDir, folderName)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return processResult{}, fmt.Errorf("failed to create output directory %s: %w", outDir, err)
	}

	transcriptDoc := renderTranscriptFile(job, asrRes, transcriptBody, names)
	if err := os.WriteFile(filepath.Join(outDir, names.transcript), []byte(transcriptDoc), 0o644); err != nil {
		return processResult{}, err
	}

	readmeDoc := renderReadmeFile(job, asrRes, sum, llmErr, w.cfg, names)
	if err := os.WriteFile(filepath.Join(outDir, "README.md"), []byte(readmeDoc), 0o644); err != nil {
		return processResult{}, err
	}

	// Only write minutes.md / acuerdos.md when an LLM generated a real summary (no empty placeholder file).
	if sum != nil {
		minutesDoc := renderMinutesFile(job, sum, nil, names)
		if err := os.WriteFile(filepath.Join(outDir, names.minutes), []byte(minutesDoc), 0o644); err != nil {
			return processResult{}, err
		}
	}

	if job.DeleteSrc {
		if w.cfg.KeepAudio {
			audioDir := filepath.Join(outDir, "audio")
			if err := os.MkdirAll(audioDir, 0o755); err == nil {
				ext := filepath.Ext(job.AudioPath)
				if w.cfg.ArchiveAudioMono || ext == "" {
					ext = ".opus"
				}
				dst := filepath.Join(audioDir, names.audioBase+ext)
				if err := archiveAudio(ctx, job.AudioPath, dst, w.cfg.ArchiveAudioMono); err != nil {
					log.Printf("[pipeline] warning: failed to archive audio to %s: %v", dst, err)
				}
			}
		} else {
			_ = os.Remove(job.AudioPath)
		}
	}

	return processResult{folder: outDir, minutesGenerated: sum != nil, noSpeech: noSpeech}, nil
}

func noSpeechTranscriptNote(lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), "es") {
		return "_(No se detectó voz en ningún canal de esta grabación.)_\n"
	}
	return "_(No detectable speech was found on either channel of this recording.)_\n"
}

// SummarizeFolder re-runs local LLM summarization on an already-transcribed folder.
func SummarizeFolder(ctx context.Context, cfg *config.Config, folder string) error {
	staticLang := cfg.EffectiveSummaryLanguage()
	names := resolveDocNames(staticLang)
	candidates := []string{names.transcript, "transcript.md", "transcripcion.md"}
	var transcriptPath string
	var raw []byte
	var readErr error
	for _, c := range candidates {
		p := filepath.Join(folder, c)
		data, err := os.ReadFile(p)
		if err == nil {
			transcriptPath = p
			raw = data
			break
		}
		readErr = err
	}
	if transcriptPath == "" {
		return fmt.Errorf("failed to read transcript.md or transcripcion.md in %s: %w", folder, readErr)
	}

	resolvedLang := staticLang
	if strings.EqualFold(strings.TrimSpace(cfg.SummaryLanguage), "auto") {
		if detected := detectLangFromTranscriptHeader(string(raw), filepath.Base(transcriptPath)); detected != "" {
			resolvedLang = cfg.ResolveSummaryLanguage(detected)
		}
	}
	names = resolveDocNames(resolvedLang)
	if filepath.Base(transcriptPath) == "transcripcion.md" && !names.isSpanish {
		if _, err := os.Stat(filepath.Join(folder, "transcript.md")); err != nil {
			names.transcript = "transcripcion.md"
		}
	} else if filepath.Base(transcriptPath) == "transcript.md" && names.isSpanish {
		if _, err := os.Stat(filepath.Join(folder, "transcripcion.md")); err != nil {
			names.transcript = "transcript.md"
		}
	}

	sum, err := llm.SummarizeWithLanguage(ctx, cfg, string(raw), resolvedLang)
	if err != nil {
		return err
	}
	job := Job{StartedAt: time.Now(), AppName: filepath.Base(folder)}
	minutesDoc := renderMinutesFile(job, sum, nil, names)
	if err := os.WriteFile(filepath.Join(folder, names.minutes), []byte(minutesDoc), 0o644); err != nil {
		return err
	}
	readmeDoc := renderReadmeFile(job, &asr.Result{Model: filepath.Base(cfg.ASRModelPath), Language: resolvedLang}, sum, nil, cfg, names)
	return os.WriteFile(filepath.Join(folder, "README.md"), []byte(readmeDoc), 0o644)
}

func detectLangFromTranscriptHeader(content, filename string) string {
	for _, marker := range []string{"language `", "idioma `"} {
		if idx := strings.Index(content, marker); idx != -1 {
			rest := content[idx+len(marker):]
			if end := strings.IndexByte(rest, '`'); end > 0 {
				lang := config.NormalizeLanguageCode(rest[:end])
				if lang != "" && lang != "auto" {
					return lang
				}
			}
		}
	}
	if filename == "transcripcion.md" {
		return "es"
	}
	return ""
}

func renderTranscriptFile(job Job, res *asr.Result, body string, names docNames) string {
	var b strings.Builder
	if names.isSpanish {
		b.WriteString("# Transcripción\n\n")
		fmt.Fprintf(&b, "- **Fecha:** %s\n", job.StartedAt.Format("2006-01-02 15:04:05"))
		if res.Duration > 0 {
			fmt.Fprintf(&b, "- **Duración:** %s\n", res.Duration.Round(time.Second))
		}
		fmt.Fprintf(&b, "- **Modelo ASR:** `%s` (`%s`, idioma `%s`)\n", res.Model, res.Backend, res.Language)
		fmt.Fprintf(&b, "- **Tiempo de transcripción:** %s\n", res.Elapsed.Round(time.Millisecond))
		if job.AppName != "" {
			fmt.Fprintf(&b, "- **Origen:** %s\n", job.AppName)
		}
	} else {
		b.WriteString("# Transcript\n\n")
		fmt.Fprintf(&b, "- **Date:** %s\n", job.StartedAt.Format("2006-01-02 15:04:05"))
		if res.Duration > 0 {
			fmt.Fprintf(&b, "- **Duration:** %s\n", res.Duration.Round(time.Second))
		}
		fmt.Fprintf(&b, "- **ASR Model:** `%s` (`%s`, language `%s`)\n", res.Model, res.Backend, res.Language)
		fmt.Fprintf(&b, "- **Transcription time:** %s\n", res.Elapsed.Round(time.Millisecond))
		if job.AppName != "" {
			fmt.Fprintf(&b, "- **Source:** %s\n", job.AppName)
		}
	}
	b.WriteString("\n---\n\n")
	b.WriteString(body)
	return b.String()
}

func renderReadmeFile(job Job, res *asr.Result, sum *llm.Summary, llmErr error, cfg *config.Config, names docNames) string {
	var b strings.Builder
	if names.isSpanish {
		title := "Sesión " + job.StartedAt.Format("2006-01-02 15:04")
		if sum != nil && sum.Title != "" {
			title = sum.Title
		}
		fmt.Fprintf(&b, "# %s\n\n", title)
		b.WriteString("## Datos de la sesión\n")
		fmt.Fprintf(&b, "- **Fecha:** %s\n", job.StartedAt.Format("2006-01-02 15:04"))
		if res.Duration > 0 {
			fmt.Fprintf(&b, "- **Duración:** %s\n", res.Duration.Round(time.Second))
		}
		fmt.Fprintf(&b, "- **Perfil:** `%s` | **ASR:** `%s`\n", cfg.Profile, res.Model)
		if res.NoSpeech {
			fmt.Fprintf(&b, "- **Voz detectada:** Ninguna (sin voz en ningún canal)\n")
		}
		if sum != nil && sum.ModelUsed != "" {
			fmt.Fprintf(&b, "- **LLM local:** `%s` (`%s`)\n", sum.ModelUsed, sum.EndpointUsed)
		} else if llmErr != nil {
			fmt.Fprintf(&b, "- **LLM local:** Pendiente (ejecuta `acta summarize <carpeta>` cuando tu servidor LLM esté activo)\n")
		} else if res.NoSpeech {
			fmt.Fprintf(&b, "- **LLM local:** Omitido (no se detectó voz)\n")
		}

		b.WriteString("\n## Archivos\n")
		if sum != nil {
			fmt.Fprintf(&b, "- `%s` — Acciones, temas tratados, acuerdos y pendientes.\n", names.minutes)
		}
		if res.NoSpeech {
			fmt.Fprintf(&b, "- `%s` — Transcripción vacía (no se detectó voz en la grabación).\n", names.transcript)
		} else {
			fmt.Fprintf(&b, "- `%s` — Transcripción completa con marcas de tiempo.\n", names.transcript)
		}

		if sum != nil && sum.ExecutiveSummary != "" {
			b.WriteString("\n## Resumen ejecutivo\n\n")
			b.WriteString(sum.ExecutiveSummary + "\n")
		}
		if sum != nil && len(sum.Participants) > 0 {
			b.WriteString("\n## Participantes mencionados\n")
			for _, p := range sum.Participants {
				fmt.Fprintf(&b, "- %s\n", p)
			}
		}
		return b.String()
	}

	title := "Session " + job.StartedAt.Format("2006-01-02 15:04")
	if sum != nil && sum.Title != "" {
		title = sum.Title
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	b.WriteString("## Session Details\n")
	fmt.Fprintf(&b, "- **Date:** %s\n", job.StartedAt.Format("2006-01-02 15:04"))
	if res.Duration > 0 {
		fmt.Fprintf(&b, "- **Duration:** %s\n", res.Duration.Round(time.Second))
	}
	fmt.Fprintf(&b, "- **Profile:** `%s` | **ASR:** `%s`\n", cfg.Profile, res.Model)
	if res.NoSpeech {
		fmt.Fprintf(&b, "- **Speech detected:** None (no speech on either channel)\n")
	}
	if sum != nil && sum.ModelUsed != "" {
		fmt.Fprintf(&b, "- **Local LLM:** `%s` (`%s`)\n", sum.ModelUsed, sum.EndpointUsed)
	} else if llmErr != nil {
		fmt.Fprintf(&b, "- **Local LLM:** Pending (run `acta summarize <folder>` once your LLM server is running)\n")
	} else if res.NoSpeech {
		fmt.Fprintf(&b, "- **Local LLM:** Skipped (no speech detected)\n")
	}

	b.WriteString("\n## Files\n")
	if sum != nil {
		fmt.Fprintf(&b, "- `%s` — Action items, topics discussed, agreements, and open questions.\n", names.minutes)
	}
	if res.NoSpeech {
		fmt.Fprintf(&b, "- `%s` — Empty transcript (no detectable speech in this recording).\n", names.transcript)
	} else {
		fmt.Fprintf(&b, "- `%s` — Full timestamped transcript.\n", names.transcript)
	}

	if sum != nil && sum.ExecutiveSummary != "" {
		b.WriteString("\n## Executive Summary\n\n")
		b.WriteString(sum.ExecutiveSummary + "\n")
	}
	if sum != nil && len(sum.Participants) > 0 {
		b.WriteString("\n## Mentioned Participants\n")
		for _, p := range sum.Participants {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	return b.String()
}

func renderMinutesFile(job Job, sum *llm.Summary, llmErr error, names docNames) string {
	var b strings.Builder
	if names.isSpanish {
		b.WriteString("# Acta de Acuerdos y Acciones\n\n")
		fmt.Fprintf(&b, "**Fecha:** %s\n\n", job.StartedAt.Format("2006-01-02 15:04"))

		if sum == nil {
			fmt.Fprintf(&b, "> **Nota:** La transcripción se guardó correctamente en `%s`, pero ningún servidor LLM local respondió al terminar la sesión.\n>\n", names.transcript)
			if llmErr != nil {
				fmt.Fprintf(&b, "> Detalle: `%s`\n>\n", llmErr.Error())
			}
			b.WriteString("> Para generar automáticamente este archivo más tarde, inicia tu servidor LLM local y ejecuta `acta summarize <ruta-de-esta-carpeta>`.\n")
			return b.String()
		}

		b.WriteString("## 1. Acciones y tareas (Checklist)\n")
		if len(sum.ActionItems) == 0 {
			b.WriteString("- *(Sin acciones explícitas identificadas)*\n")
		} else {
			for _, t := range sum.ActionItems {
				fmt.Fprintf(&b, "- [ ] %s\n", t)
			}
		}

		b.WriteString("\n## 2. Temas tratados\n")
		if len(sum.TopicsDiscussed) == 0 {
			b.WriteString("- *(Sin temas específicos registrados)*\n")
		} else {
			for _, s := range sum.TopicsDiscussed {
				fmt.Fprintf(&b, "- %s\n", s)
			}
		}

		b.WriteString("\n## 3. Acuerdos y decisiones\n")
		if len(sum.Agreements) == 0 {
			b.WriteString("- *(Sin acuerdos explícitos registrados)*\n")
		} else {
			for _, a := range sum.Agreements {
				fmt.Fprintf(&b, "- %s\n", a)
			}
		}

		b.WriteString("\n## 4. Preguntas abiertas y pendientes\n")
		if len(sum.OpenQuestions) == 0 {
			b.WriteString("- *(Ninguno)*\n")
		} else {
			for _, p := range sum.OpenQuestions {
				fmt.Fprintf(&b, "- %s\n", p)
			}
		}
		return b.String()
	}

	b.WriteString("# Meeting Minutes & Action Items\n\n")
	fmt.Fprintf(&b, "**Date:** %s\n\n", job.StartedAt.Format("2006-01-02 15:04"))

	if sum == nil {
		fmt.Fprintf(&b, "> **Note:** The full transcript was saved to `%s`, but no local LLM server responded when the session ended.\n>\n", names.transcript)
		if llmErr != nil {
			fmt.Fprintf(&b, "> Details: `%s`\n>\n", llmErr.Error())
		}
		b.WriteString("> To generate this file later, start your local LLM server and run `acta summarize <path-to-this-folder>`.\n")
		return b.String()
	}

	b.WriteString("## 1. Action Items (Checklist)\n")
	if len(sum.ActionItems) == 0 {
		b.WriteString("- *(No explicit action items identified)*\n")
	} else {
		for _, t := range sum.ActionItems {
			fmt.Fprintf(&b, "- [ ] %s\n", t)
		}
	}

	b.WriteString("\n## 2. Topics Discussed\n")
	if len(sum.TopicsDiscussed) == 0 {
		b.WriteString("- *(No specific topics recorded)*\n")
	} else {
		for _, s := range sum.TopicsDiscussed {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}

	b.WriteString("\n## 3. Agreements & Decisions\n")
	if len(sum.Agreements) == 0 {
		b.WriteString("- *(No explicit agreements recorded)*\n")
	} else {
		for _, a := range sum.Agreements {
			fmt.Fprintf(&b, "- %s\n", a)
		}
	}

	b.WriteString("\n## 4. Open Questions & Follow-ups\n")
	if len(sum.OpenQuestions) == 0 {
		b.WriteString("- *(None)*\n")
	} else {
		for _, p := range sum.OpenQuestions {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}

	return b.String()
}

// archiveAudio moves src to dst, or mixes it down to centered mono Opus when mono is true.
// If mono conversion fails, it falls back to preserving the original stereo file so audio is never lost.
func archiveAudio(ctx context.Context, src, dst string, mono bool) error {
	if !mono {
		return moveFile(src, dst)
	}
	tmpDst := dst + ".tmp.opus"
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-hide_banner", "-loglevel", "error",
		"-i", src, "-vn", "-ac", "1", "-c:a", "libopus", "-b:a", "48k", "-ar", "48000", tmpDst)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(tmpDst)
		log.Printf("[pipeline] warning: mono downmix failed (%v: %s); keeping original stereo audio", err, strings.TrimSpace(string(out)))
		fallbackDst := dst
		if srcExt := filepath.Ext(src); srcExt != "" && srcExt != filepath.Ext(dst) {
			fallbackDst = strings.TrimSuffix(dst, filepath.Ext(dst)) + srcExt
		}
		return moveFile(src, fallbackDst)
	}
	if err := os.Rename(tmpDst, dst); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	return os.Remove(src)
}

func moveFile(src, dst string) error {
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
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
