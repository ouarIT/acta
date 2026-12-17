// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package llm

import (
	"strings"
	"testing"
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
