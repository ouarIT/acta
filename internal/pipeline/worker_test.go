// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package pipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/asr"
	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/llm"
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
}
