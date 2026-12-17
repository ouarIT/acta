// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ouarIT/acta/internal/config"
)

func TestSanitizeSlug(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Release Planning / Version 1.0!!", "release-planning-version-10"},
		{"Planificación de Lanzamiento / Versión 1.0!!", "planificacion-de-lanzamiento-version-10"},
		{"   !!!   ", "session"},
	}
	for _, tc := range cases {
		if got := SanitizeSlug(tc.in); got != tc.want {
			t.Errorf("SanitizeSlug(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExtractJSONObject(t *testing.T) {
	raw := "<think>analyzing...</think>\n```json\n{\"slug\":\"demo\",\"title\":\"Hello\"}\n```"
	got := extractJSONObject(raw)
	want := `{"slug":"demo","title":"Hello"}`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPromptsForLanguage(t *testing.T) {
	enSys, enUser := promptsForLanguage("en")
	if !strings.Contains(enSys, "in English") || !strings.Contains(enUser, "Session transcript") {
		t.Fatalf("expected English prompt, got %q / %q", enSys, enUser)
	}
	esSys, esUser := promptsForLanguage("es")
	if !strings.Contains(esSys, "en español") || !strings.Contains(esUser, "Transcripción") {
		t.Fatalf("expected Spanish prompt, got %q / %q", esSys, esUser)
	}
}

func TestSplitTranscriptChunksUTF8AndOverlap(t *testing.T) {
	short := "Short transcript."
	if got := splitTranscriptChunks(short, 100, 10); len(got) != 1 || got[0] != short {
		t.Fatalf("expected single chunk for short input, got %v", got)
	}

	var b strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "**[00:%02d] Yo:** Revisión técnica número %d con acentos áéíóúñ.\n", i, i)
	}
	full := b.String()
	chunks := splitTranscriptChunks(full, 140, 30)
	if len(chunks) < 4 {
		t.Fatalf("expected >=4 chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len([]rune(c)) > 140 {
			t.Errorf("chunk %d exceeds maxChars: %d runes", i, len([]rune(c)))
		}
	}
	// Verify beginning, middle, and end lines all appear across chunks (zero omission).
	joined := strings.Join(chunks, "\n")
	for _, needle := range []string{"número 1 ", "número 6 ", "número 12 "} {
		if !strings.Contains(joined, needle) {
			t.Errorf("missing %q across chunks", needle)
		}
	}
}

func TestSummarizeMapReduceConsolidatesAllChunks(t *testing.T) {
	var mu sync.Mutex
	var userMessages []string
	var systemMessages []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"local-test-model"}]}`))
		case "/v1/chat/completions":
			var req chatRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			systemMessages = append(systemMessages, req.Messages[0].Content)
			userMsg := req.Messages[1].Content
			userMessages = append(userMessages, userMsg)
			callNum := len(userMessages)
			mu.Unlock()

			var respObj Summary
			if strings.Contains(userMsg, "Resúmenes parciales") {
				respObj = Summary{
					Slug:             "plan-migracion-completa",
					Title:            "Plan de Migración Completa",
					ExecutiveSummary: "Resumen consolidado de inicio, mitad y cierre.",
					ActionItems:      []string{"Preparar entorno", "Migrar base de datos", "Validar producción"},
					TopicsDiscussed:  []string{"Inicio", "Fase intermedia", "Cierre"},
					Agreements:       []string{"Desplegar el viernes"},
					OpenQuestions:    []string{"Confirmar ventana"},
					Participants:     []string{"Equipo plataforma"},
				}
			} else {
				respObj = Summary{
					Slug:             fmt.Sprintf("chunk-%d", callNum),
					Title:            fmt.Sprintf("Bloque %d", callNum),
					ExecutiveSummary: fmt.Sprintf("Resumen del bloque %d.", callNum),
					ActionItems:      []string{fmt.Sprintf("Acción bloque %d", callNum)},
					TopicsDiscussed:  []string{fmt.Sprintf("Tema bloque %d", callNum)},
					Agreements:       []string{},
					OpenQuestions:    []string{},
					Participants:     []string{},
				}
			}
			encoded, _ := json.Marshal(respObj)
			chatResp := map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": string(encoded)}},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(chatResp)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultLaptopConfig()
	cfg.SummaryLanguage = "auto"
	cfg.LLMMaxChars = 120
	cfg.LLMEndpoints = []config.LLMEndpoint{
		{Name: "mock-local", BaseURL: srv.URL + "/v1", Model: "auto"},
	}

	transcript := strings.Join([]string{
		"**[00:01] Yo:** Punto de inicio: preparar entorno de pruebas.",
		"**[05:00] Hablante 1:** Punto intermedio crítico: migrar la base de datos sin perder registros.",
		"**[10:00] Hablante 2:** Punto de cierre: validar producción y confirmar ventana del viernes.",
	}, "\n")

	sum, err := SummarizeWithLanguage(context.Background(), cfg, transcript, "es")
	if err != nil {
		t.Fatalf("SummarizeWithLanguage failed: %v", err)
	}
	if sum.Title != "Plan de Migración Completa" || sum.Slug != "plan-migracion-completa" {
		t.Fatalf("unexpected reduced summary: %+v", sum)
	}
	if sum.ModelUsed != "local-test-model" || sum.EndpointUsed != "mock-local" {
		t.Fatalf("unexpected endpoint metadata: %+v", sum)
	}
	if len(userMessages) < 3 {
		t.Fatalf("expected map calls + reduce call (>=3 total), got %d", len(userMessages))
	}
	// Ensure the middle section was sent to the LLM (not omitted).
	allSent := strings.Join(userMessages, "\n")
	if !strings.Contains(allSent, "Punto intermedio crítico") {
		t.Fatalf("middle section was not included in map calls")
	}
	if !strings.Contains(userMessages[len(userMessages)-1], "Resúmenes parciales") {
		t.Fatalf("final call was not the Spanish reduce prompt: %s", userMessages[len(userMessages)-1])
	}
}
