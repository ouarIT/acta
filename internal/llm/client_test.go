// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package llm

import "testing"

func TestSanitizeSlug(t *testing.T) {
	got := SanitizeSlug("Planificación de Lanzamiento / Versión 1.0!!")
	want := "planificacion-de-lanzamiento-version-10"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExtractJSONObject(t *testing.T) {
	raw := "<think>analizando...</think>\n```json\n{\"slug\":\"prueba\",\"titulo\":\"Hola\"}\n```"
	got := extractJSONObject(raw)
	want := `{"slug":"prueba","titulo":"Hola"}`
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
