// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultLanguagesAndApplyLanguage(t *testing.T) {
	desktop := DefaultDesktopConfig()
	if !desktop.NotificationsEnabled {
		t.Fatalf("expected NotificationsEnabled=true by default on desktop profile")
	}

	cfg := DefaultLaptopConfig()
	if !cfg.NotificationsEnabled {
		t.Fatalf("expected NotificationsEnabled=true by default on laptop profile")
	}
	if cfg.ASRLanguage != "en" || cfg.SummaryLanguage != "en" {
		t.Fatalf("expected English defaults, got asr=%q summary=%q", cfg.ASRLanguage, cfg.SummaryLanguage)
	}
	if cfg.SpeakerSelf != "Me" || cfg.SpeakerRemote != "Participants" {
		t.Fatalf("unexpected default speaker labels: %q / %q", cfg.SpeakerSelf, cfg.SpeakerRemote)
	}

	if err := cfg.ApplyLanguage("es"); err != nil {
		t.Fatalf("ApplyLanguage(es) failed: %v", err)
	}
	if cfg.ASRLanguage != "es" || cfg.SummaryLanguage != "es" || cfg.SpeakerSelf != "Yo" || cfg.SpeakerRemote != "Interlocutores" {
		t.Fatalf("unexpected Spanish preset values: %+v", cfg)
	}

	if err := cfg.ApplyLanguage("invalid"); err == nil {
		t.Fatalf("expected error for unsupported language preset")
	}
}

func TestLoadLegacyConfigWithoutSummaryLanguage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{"profile":"laptop","asr_language":"es","speaker_self":"Yo","speaker_remote":"Interlocutores"}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := cfg.EffectiveSummaryLanguage(); got != "es" {
		t.Fatalf("expected legacy config to resolve summary language to 'es', got %q", got)
	}
	if !cfg.NotificationsEnabled {
		t.Fatalf("expected NotificationsEnabled=true when omitted from config")
	}
}
