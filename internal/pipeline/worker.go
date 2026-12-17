// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipeline

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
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
				folder, err := w.ProcessNow(ctx, job)
				if err != nil {
					log.Printf("[pipeline] error procesando %s: %v", job.AudioPath, err)
					w.notifier.Warn("pipeline-err", "Error al procesar acta", err.Error(), 0)
				} else {
					log.Printf("[pipeline] acta lista en %s", folder)
					w.notifier.Done("Acta generada", "Guardada en "+folder)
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

// ProcessNow runs ASR -> LLM -> Markdown folder generation synchronously.
func (w *Worker) ProcessNow(ctx context.Context, job Job) (string, error) {
	if job.StartedAt.IsZero() {
		job.StartedAt = time.Now()
	}
	log.Printf("[pipeline] transcribiendo %s (stereo_split=%v)...", job.AudioPath, job.StereoSplit)
	asrRes, err := asr.Transcribe(ctx, w.cfg, job.AudioPath, job.StereoSplit)
	if err != nil {
		return "", err
	}
	transcriptBody := asrRes.RenderMarkdown()
	if strings.TrimSpace(transcriptBody) == "" {
		return "", fmt.Errorf("la transcripción resultó vacía (sin voz detectable)")
	}

	log.Printf("[pipeline] transcripción lista (%d segmentos en %s). Generando acta local...",
		len(asrRes.Segments), asrRes.Elapsed.Round(time.Millisecond))

	sum, llmErr := llm.Summarize(ctx, w.cfg, transcriptBody)
	if llmErr != nil {
		log.Printf("[pipeline] aviso: LLM local no disponible (%v). Se guardará la transcripción completa.", llmErr)
	}

	slug := "sesion"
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
		return "", fmt.Errorf("error creando carpeta destino %s: %w", outDir, err)
	}

	transcriptDoc := renderTranscriptFile(job, asrRes, transcriptBody)
	if err := os.WriteFile(filepath.Join(outDir, "transcripcion.md"), []byte(transcriptDoc), 0o644); err != nil {
		return "", err
	}

	readmeDoc := renderReadmeFile(job, asrRes, sum, llmErr, w.cfg)
	if err := os.WriteFile(filepath.Join(outDir, "README.md"), []byte(readmeDoc), 0o644); err != nil {
		return "", err
	}

	acuerdosDoc := renderAcuerdosFile(job, sum, llmErr)
	if err := os.WriteFile(filepath.Join(outDir, "acuerdos.md"), []byte(acuerdosDoc), 0o644); err != nil {
		return "", err
	}

	if job.DeleteSrc {
		if w.cfg.KeepAudio {
			audioDir := filepath.Join(outDir, "audio")
			if err := os.MkdirAll(audioDir, 0o755); err == nil {
				dst := filepath.Join(audioDir, "grabacion"+filepath.Ext(job.AudioPath))
				if err := moveFile(job.AudioPath, dst); err != nil {
					log.Printf("[pipeline] aviso moviendo audio a %s: %v", dst, err)
				}
			}
		} else {
			_ = os.Remove(job.AudioPath)
		}
	}

	return outDir, nil
}

// SummarizeFolder re-runs local LLM summarization on an already-transcribed folder.
func SummarizeFolder(ctx context.Context, cfg *config.Config, folder string) error {
	transcriptPath := filepath.Join(folder, "transcripcion.md")
	raw, err := os.ReadFile(transcriptPath)
	if err != nil {
		return fmt.Errorf("no se pudo leer %s: %w", transcriptPath, err)
	}
	sum, err := llm.Summarize(ctx, cfg, string(raw))
	if err != nil {
		return err
	}
	job := Job{StartedAt: time.Now(), AppName: filepath.Base(folder)}
	acuerdosDoc := renderAcuerdosFile(job, sum, nil)
	if err := os.WriteFile(filepath.Join(folder, "acuerdos.md"), []byte(acuerdosDoc), 0o644); err != nil {
		return err
	}
	readmeDoc := renderReadmeFile(job, &asr.Result{Model: filepath.Base(cfg.ASRModelPath), Language: cfg.ASRLanguage}, sum, nil, cfg)
	return os.WriteFile(filepath.Join(folder, "README.md"), []byte(readmeDoc), 0o644)
}

func renderTranscriptFile(job Job, res *asr.Result, body string) string {
	var b strings.Builder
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
	b.WriteString("\n---\n\n")
	b.WriteString(body)
	return b.String()
}

func renderReadmeFile(job Job, res *asr.Result, sum *llm.Summary, llmErr error, cfg *config.Config) string {
	var b strings.Builder
	title := "Sesión " + job.StartedAt.Format("2006-01-02 15:04")
	if sum != nil && sum.Titulo != "" {
		title = sum.Titulo
	}
	fmt.Fprintf(&b, "# %s\n\n", title)
	b.WriteString("## Datos de la sesión\n")
	fmt.Fprintf(&b, "- **Fecha:** %s\n", job.StartedAt.Format("2006-01-02 15:04"))
	if res.Duration > 0 {
		fmt.Fprintf(&b, "- **Duración:** %s\n", res.Duration.Round(time.Second))
	}
	fmt.Fprintf(&b, "- **Perfil:** `%s` | **ASR:** `%s`\n", cfg.Profile, res.Model)
	if sum != nil && sum.ModelUsed != "" {
		fmt.Fprintf(&b, "- **LLM local:** `%s` (`%s`)\n", sum.ModelUsed, sum.EndpointUsed)
	} else if llmErr != nil {
		fmt.Fprintf(&b, "- **LLM local:** Pendiente (ejecuta `acta summarize <carpeta>` cuando tu servidor LLM esté activo)\n")
	}

	b.WriteString("\n## Archivos\n")
	b.WriteString("- `acuerdos.md` — Acciones, temas tratados, acuerdos y pendientes.\n")
	b.WriteString("- `transcripcion.md` — Transcripción completa con marcas de tiempo.\n")

	if sum != nil && sum.ResumenEjecutivo != "" {
		b.WriteString("\n## Resumen ejecutivo\n\n")
		b.WriteString(sum.ResumenEjecutivo + "\n")
	}
	if sum != nil && len(sum.Participantes) > 0 {
		b.WriteString("\n## Participantes mencionados\n")
		for _, p := range sum.Participantes {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}
	return b.String()
}

func renderAcuerdosFile(job Job, sum *llm.Summary, llmErr error) string {
	var b strings.Builder
	b.WriteString("# Acta de Acuerdos y Acciones\n\n")
	fmt.Fprintf(&b, "**Fecha:** %s\n\n", job.StartedAt.Format("2006-01-02 15:04"))

	if sum == nil {
		b.WriteString("> **Nota:** La transcripción se guardó correctamente en `transcripcion.md`, pero ningún servidor LLM local respondió al terminar la sesión.\n>\n")
		if llmErr != nil {
			fmt.Fprintf(&b, "> Detalle: `%s`\n>\n", llmErr.Error())
		}
		b.WriteString("> Para generar automáticamente este archivo más tarde, inicia tu servidor LLM local y ejecuta `acta summarize <ruta-de-esta-carpeta>`.\n")
		return b.String()
	}

	b.WriteString("## 1. Acciones y tareas (Checklist)\n")
	if len(sum.Acciones) == 0 {
		b.WriteString("- *(Sin acciones explícitas identificadas)*\n")
	} else {
		for _, t := range sum.Acciones {
			fmt.Fprintf(&b, "- [ ] %s\n", t)
		}
	}

	b.WriteString("\n## 2. Temas tratados\n")
	if len(sum.TemasTratados) == 0 {
		b.WriteString("- *(Sin temas específicos registrados)*\n")
	} else {
		for _, s := range sum.TemasTratados {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}

	b.WriteString("\n## 3. Acuerdos y decisiones\n")
	if len(sum.Acuerdos) == 0 {
		b.WriteString("- *(Sin acuerdos explícitos registrados)*\n")
	} else {
		for _, a := range sum.Acuerdos {
			fmt.Fprintf(&b, "- %s\n", a)
		}
	}

	b.WriteString("\n## 4. Preguntas abiertas y pendientes\n")
	if len(sum.PreguntasAbiertas) == 0 {
		b.WriteString("- *(Ninguno)*\n")
	} else {
		for _, p := range sum.PreguntasAbiertas {
			fmt.Fprintf(&b, "- %s\n", p)
		}
	}

	return b.String()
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
