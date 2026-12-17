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

	if err := cfg.ApplyLanguage("auto"); err != nil {
		t.Fatalf("ApplyLanguage(auto) failed: %v", err)
	}
	if cfg.ASRLanguage != "auto" || cfg.SummaryLanguage != "auto" {
		t.Fatalf("unexpected auto language preset values: %+v", cfg)
	}
	if got := cfg.ResolveSummaryLanguage("es-MX"); got != "es" {
		t.Fatalf("ResolveSummaryLanguage(es-MX) = %q, want 'es'", got)
	}
	if got := cfg.ResolveSummaryLanguage(""); got != "en" {
		t.Fatalf("ResolveSummaryLanguage('') = %q, want fallback 'en'", got)
	}

	if err := cfg.ApplyLanguage("invalid"); err == nil {
		t.Fatalf("expected error for unsupported language preset")
	}
}

func TestDiarizeArchiveMonoAndSpoolDefaults(t *testing.T) {
	xdgData := filepath.Join(t.TempDir(), "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)

	cfg := DefaultDesktopConfig()
	if cfg.ASRDiarize {
		t.Fatalf("expected ASRDiarize=false by default")
	}
	if !cfg.ArchiveAudioMono {
		t.Fatalf("expected ArchiveAudioMono=true by default")
	}
	wantModel := filepath.Join(xdgData, "acta", "models", "Nemotron-3-Diarization.q8_0.gguf")
	if cfg.ASRDiarizeModelPath != wantModel {
		t.Fatalf("ASRDiarizeModelPath = %q, want %q", cfg.ASRDiarizeModelPath, wantModel)
	}
	wantSpool := filepath.Join(xdgData, "acta", "spool")
	if got := SpoolDir(); got != wantSpool {
		t.Fatalf("SpoolDir() = %q, want %q", got, wantSpool)
	}
}

func TestLoadAutoLanguageAndArchiveMonoFalse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
		"profile": "laptop",
		"asr_language": "auto",
		"summary_language": "auto",
		"asr_diarize": true,
		"asr_diarize_model_path": "~/models/diar.gguf",
		"archive_audio_mono": false
	}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ASRLanguage != "auto" || cfg.SummaryLanguage != "auto" {
		t.Fatalf("expected auto languages preserved, got asr=%q summary=%q", cfg.ASRLanguage, cfg.SummaryLanguage)
	}
	if !cfg.ASRDiarize {
		t.Fatalf("expected ASRDiarize=true")
	}
	if cfg.ArchiveAudioMono {
		t.Fatalf("expected ArchiveAudioMono=false when explicitly set")
	}
	if cfg.ASRDiarizeModelPath == "~/models/diar.gguf" {
		t.Fatalf("expected tilde expansion for ASRDiarizeModelPath")
	}
	if got := cfg.ResolveSummaryLanguage("es"); got != "es" {
		t.Fatalf("ResolveSummaryLanguage('es') = %q, want 'es'", got)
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
	if !cfg.ArchiveAudioMono {
		t.Fatalf("expected ArchiveAudioMono=true when omitted from legacy config")
	}
}

func TestSaveLoadPreservesEmptyDiarizeModelPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultLaptopConfig()
	cfg.ASRDiarize = true
	cfg.ASRDiarizeModelPath = ""

	if err := Save(cfg, path); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !loaded.ASRDiarize {
		t.Fatalf("expected ASRDiarize=true after round-trip")
	}
	if loaded.ASRDiarizeModelPath != "" {
		t.Fatalf("expected empty ASRDiarizeModelPath preserved after Save+Load, got %q", loaded.ASRDiarizeModelPath)
	}
}
