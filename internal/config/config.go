// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LLMEndpoint defines an OpenAI-compatible local or private-LAN LLM endpoint.
type LLMEndpoint struct {
	Name    string `json:"name"`
	BaseURL string `json:"base_url"` // e.g. http://127.0.0.1:8000/v1 or http://127.0.0.1:11434/v1
	Model   string `json:"model"`    // "auto" discovers first available model via /v1/models
	APIKey  string `json:"api_key,omitempty"`
}

// Config holds all runtime settings for the acta single-binary daemon and CLI.
type Config struct {
	Profile string `json:"profile"` // "desktop" or "laptop"

	// Output and storage
	OutputDir        string `json:"output_dir"`
	KeepAudio        bool   `json:"keep_audio"`
	ArchiveAudioMono bool   `json:"archive_audio_mono"`
	SpeakerSelf      string `json:"speaker_self"`
	SpeakerRemote    string `json:"speaker_remote"`

	// ASR (CrispASR + Cohere Transcribe 2 / Nano)
	ASRBinary           string `json:"asr_binary"`
	ASRBackend          string `json:"asr_backend"`                // "cohere_v2"
	ASRModelPath        string `json:"asr_model_path"`             // path to GGUF weights
	ASRGpuBackend       string `json:"asr_gpu_backend"`            // "vulkan", "cpu", or "auto"
	ASRLanguage         string `json:"asr_language"`               // ISO-639-1 code (e.g. "en", "es") or "auto"
	SummaryLanguage     string `json:"summary_language,omitempty"` // "en" (default), "es", or "auto"
	ASRMode             string `json:"asr_mode"`                   // "clean" or "verbatim"
	ASRThreads          int    `json:"asr_threads"`
	ASRVADEnabled       bool   `json:"asr_vad_enabled"`
	ASRDiarize          bool   `json:"asr_diarize"`            // optional local speaker diarization (no persistent biometrics)
	ASRDiarizeModelPath string `json:"asr_diarize_model_path"` // path to sortformer GGUF weights (empty = session-scoped clustering)

	// LLM endpoints tried in order (OpenAI-compatible: Ollama, vLLM, llama-server)
	LLMEndpoints  []LLMEndpoint `json:"llm_endpoints"`
	LLMTimeoutSec int           `json:"llm_timeout_sec"`
	LLMMaxChars   int           `json:"llm_max_chars"`

	// Automatic call detection (PipeWire)
	AllowedApps       []string `json:"allowed_apps"`
	DebounceStartSec  int      `json:"debounce_start_sec"`  // ignore brief browser mic probes
	ReconnectGraceSec int      `json:"reconnect_grace_sec"` // keep same session on tab refresh
	MinDurationSec    int      `json:"min_duration_sec"`    // discard short aborted calls

	// Real-time audio signal telemetry thresholds
	MicZeroAlertSec    int     `json:"mic_zero_alert_sec"`
	RemoteZeroAlertSec int     `json:"remote_zero_alert_sec"`
	AsymmetryAlertSec  int     `json:"asymmetry_alert_sec"`
	DeadAirStopSec     int     `json:"dead_air_stop_sec"`
	VoiceThresholdDBFS float64 `json:"voice_threshold_dbfs"`
	DigitalZeroDBFS    float64 `json:"digital_zero_dbfs"`

	// Desktop notifications
	NotificationsEnabled bool `json:"notifications_enabled"`
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// defaultOutputDir resolves XDG_DOCUMENTS_DIR/acta across localized Linux desktops,
// falling back to ~/acta-notes if user-dirs.dirs is unavailable.
func defaultOutputDir() string {
	if docEnv := os.Getenv("XDG_DOCUMENTS_DIR"); docEnv != "" {
		return filepath.Join(docEnv, "acta")
	}
	cfgHome := os.Getenv("XDG_CONFIG_HOME")
	if cfgHome == "" {
		cfgHome = filepath.Join(homeDir(), ".config")
	}
	f, err := os.Open(filepath.Join(cfgHome, "user-dirs.dirs"))
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "XDG_DOCUMENTS_DIR=") {
				continue
			}
			val := strings.TrimPrefix(line, "XDG_DOCUMENTS_DIR=")
			val = strings.Trim(val, `"'`)
			val = strings.ReplaceAll(val, "$HOME", homeDir())
			if val != "" {
				return filepath.Join(val, "acta")
			}
		}
	}
	return filepath.Join(homeDir(), "acta-notes")
}

// ConfigPath returns the standard XDG config file path (~/.config/acta/config.json).
func ConfigPath() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "acta", "config.json")
	}
	return filepath.Join(homeDir(), ".config", "acta", "config.json")
}

// RuntimeDir returns the per-user runtime directory for the daemon control socket.
func RuntimeDir() string {
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return filepath.Join(xdg, "acta")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("acta-%d", os.Getuid()))
}

// SocketPath returns the UNIX domain socket path for daemon IPC.
func SocketPath() string {
	return filepath.Join(RuntimeDir(), "acta.sock")
}

// LockPath returns the single-instance daemon lock file path.
func LockPath() string {
	return filepath.Join(RuntimeDir(), "acta.lock")
}

// ModelsDir returns ${XDG_DATA_HOME:-$HOME/.local/share}/acta/models.
func ModelsDir() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "acta", "models")
	}
	return filepath.Join(homeDir(), ".local", "share", "acta", "models")
}

// SpoolDir returns ${XDG_DATA_HOME:-$HOME/.local/share}/acta/spool for crash-safe active recordings.
func SpoolDir() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "acta", "spool")
	}
	return filepath.Join(homeDir(), ".local", "share", "acta", "spool")
}

// ExpandPath expands a leading "~/" into the user's home directory.
func ExpandPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(homeDir(), p[2:])
	}
	return p
}

func defaultAllowedApps() []string {
	return []string{
		"firefox",
		"chromium",
		"google-chrome",
		"chrome",
		"brave",
		"msedge",
		"vivaldi",
		"zen",
		"opera",
		"teams",
		"teams-for-linux",
		"zoom",
		"slack",
		"meet",
	}
}

// DefaultDesktopConfig returns a profile tuned for workstations with a discrete GPU (Vulkan/ROCm/CUDA)
// using Cohere Transcribe 2 (2B) and local OpenAI-compatible LLM endpoints.
func DefaultDesktopConfig() *Config {
	return &Config{
		Profile:          "desktop",
		OutputDir:        defaultOutputDir(),
		KeepAudio:        true,
		ArchiveAudioMono: true,
		SpeakerSelf:      "Me",
		SpeakerRemote:    "Participants",

		ASRBinary:           "crispasr",
		ASRBackend:          "cohere_v2",
		ASRModelPath:        filepath.Join(ModelsDir(), "cohere-transcribe-2-q6_k.gguf"),
		ASRGpuBackend:       "vulkan",
		ASRLanguage:         "en",
		SummaryLanguage:     "en",
		ASRMode:             "clean",
		ASRThreads:          8,
		ASRVADEnabled:       true,
		ASRDiarize:          false,
		ASRDiarizeModelPath: filepath.Join(ModelsDir(), "Nemotron-3-Diarization.q8_0.gguf"),

		LLMEndpoints: []LLMEndpoint{
			{
				Name:    "vllm-local",
				BaseURL: "http://127.0.0.1:8000/v1",
				Model:   "auto",
			},
			{
				Name:    "ollama-local",
				BaseURL: "http://127.0.0.1:11434/v1",
				Model:   "auto",
			},
		},
		LLMTimeoutSec: 300,
		LLMMaxChars:   20000,

		AllowedApps:       defaultAllowedApps(),
		DebounceStartSec:  5,
		ReconnectGraceSec: 45,
		MinDurationSec:    60,

		MicZeroAlertSec:    15,
		RemoteZeroAlertSec: 30,
		AsymmetryAlertSec:  180,
		DeadAirStopSec:     300,
		VoiceThresholdDBFS: -48.0,
		DigitalZeroDBFS:    -85.0,

		NotificationsEnabled: true,
	}
}

// DefaultLaptopConfig returns a lightweight profile tuned for laptops with integrated graphics
// using Cohere Transcribe 2 Nano (450M) and a local Ollama server.
func DefaultLaptopConfig() *Config {
	cfg := DefaultDesktopConfig()
	cfg.Profile = "laptop"
	cfg.ASRModelPath = filepath.Join(ModelsDir(), "cohere-transcribe-2-nano-q8_0.gguf")
	cfg.ASRGpuBackend = "auto"
	cfg.ASRThreads = 6
	cfg.LLMEndpoints = []LLMEndpoint{
		{
			Name:    "ollama-local",
			BaseURL: "http://127.0.0.1:11434/v1",
			Model:   "auto",
		},
	}
	return cfg
}

// ApplyLanguage configures language-sensitive defaults (ASR language, summary language, speaker labels).
// Built-in presets: "en" (primary/default), "es" (secondary), and "auto" (automatic language detection).
func (c *Config) ApplyLanguage(lang string) error {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "en":
		c.ASRLanguage = "en"
		c.SummaryLanguage = "en"
		c.SpeakerSelf = "Me"
		c.SpeakerRemote = "Participants"
	case "es":
		c.ASRLanguage = "es"
		c.SummaryLanguage = "es"
		c.SpeakerSelf = "Yo"
		c.SpeakerRemote = "Interlocutores"
	case "auto":
		c.ASRLanguage = "auto"
		c.SummaryLanguage = "auto"
		c.SpeakerSelf = "Me"
		c.SpeakerRemote = "Participants"
	default:
		return fmt.Errorf("unsupported language %q (use 'en', 'es', or 'auto')", lang)
	}
	return nil
}

// NormalizeLanguageCode extracts a lowercase primary ISO-639-1 code (e.g. "es-MX" -> "es").
func NormalizeLanguageCode(lang string) string {
	s := strings.ToLower(strings.TrimSpace(lang))
	if idx := strings.IndexAny(s, "-_"); idx > 0 {
		s = s[:idx]
	}
	return s
}

// ResolveSummaryLanguage resolves the language code for LLM prompts, Markdown templates, and diarized labels.
// When summary_language is "auto" (or empty), detectedLang takes precedence over asr_language, falling back to "en".
func (c *Config) ResolveSummaryLanguage(detectedLang string) string {
	lang := NormalizeLanguageCode(c.SummaryLanguage)
	if lang != "" && lang != "auto" {
		return lang
	}
	if det := NormalizeLanguageCode(detectedLang); det != "" && det != "auto" {
		return det
	}
	if asrLang := NormalizeLanguageCode(c.ASRLanguage); asrLang != "" && asrLang != "auto" {
		return asrLang
	}
	return "en"
}

// EffectiveSummaryLanguage returns the statically resolved language code for LLM summaries and generated Markdown.
func (c *Config) EffectiveSummaryLanguage() string {
	return c.ResolveSummaryLanguage("")
}

// Load reads config from disk, or returns DefaultDesktopConfig if it does not exist yet.
func Load(path string) (*Config, error) {
	if path == "" {
		path = ConfigPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultDesktopConfig(), nil
		}
		return nil, fmt.Errorf("failed to read config %s: %w", path, err)
	}
	cfg := DefaultDesktopConfig()
	cfg.SummaryLanguage = ""
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config %s: %w", path, err)
	}
	if cfg.SummaryLanguage == "" {
		if strings.EqualFold(strings.TrimSpace(cfg.ASRLanguage), "auto") {
			cfg.SummaryLanguage = "auto"
		} else {
			cfg.SummaryLanguage = cfg.EffectiveSummaryLanguage()
		}
	}
	cfg.OutputDir = ExpandPath(cfg.OutputDir)
	cfg.ASRModelPath = ExpandPath(cfg.ASRModelPath)
	cfg.ASRDiarizeModelPath = ExpandPath(cfg.ASRDiarizeModelPath)
	return cfg, nil
}

// Save writes the configuration file formatted as readable JSON.
func Save(cfg *Config, path string) error {
	if path == "" {
		path = ConfigPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}
