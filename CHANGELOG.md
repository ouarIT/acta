# Changelog

All notable changes to **`acta`** will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

> **Note (`0.x` pre-1.0):** While `acta` is on `0.x` versions, CLI flags, output filenames, and `~/.config/acta/config.json` fields may change between minor releases without a stability guarantee.

## [Unreleased]

### Added
- Optional local speaker diarization (`asr_diarize` and `asr_diarize_model_path` in `config.json`, validated by `acta doctor`):
  - Uses CrispASR native GGUF Sortformer (`--diarize-method sortformer` with SHA-256 pinned NVIDIA Nemotron-3-Diarization weights) or session-scoped anonymous `--diarize-speakers` fallback — never persistent biometrics or `--speaker-db`.
  - In stereo mode, keeps Left channel as `speaker_self` (`Me` / `Yo`) and maps Right-channel clusters to `Speaker 1`, `Speaker 2`, ... (or `Hablante 1`, `Hablante 2`, ... when resolved language is Spanish); also applies to mono `acta import` runs.
- Interactive pure-bash setup wizard and `--auto` non-interactive mode in `deploy/install.sh`:
  - Detects architecture (`x86_64` / `aarch64`), RAM, Vulkan GPU readiness, locale, and Linux distro (`/etc/os-release`), displaying exact copy-paste package commands (`pacman`, `dnf`, `apt`, `zypper`) for missing runtime tools without running `sudo`.
  - Adds Linux `aarch64` support (`crispasr-linux-arm64.tar.gz` pinned by SHA-256), optional Sortformer model download (`--diarize`), custom `allowed_apps` (`--extra-apps`), mono archive selection (`--no-archive-mono`), and graceful non-systemd Linux compatibility (`--no-systemd` or missing `systemctl`).
- Optional automatic language detection (`asr_language: "auto"` passing `-l auto --lid-backend probe` to `crispasr`), reading detected language from CrispASR JSON to drive LLM prompts, Markdown templates, and diarized speaker labels when `summary_language: "auto"`.
- Centered mono audio archiving (`archive_audio_mono`, default `true`): retains internal stereo L/R capture and transcription while downmixing archived `audio/recording.opus` (`grabacion.opus`) to centered mono for comfortable headphone playback (with automatic stereo fallback on conversion error).
- Crash-safe persistent recording spool (`${XDG_DATA_HOME:-$HOME/.local/share}/acta/spool`) with automatic orphan segment/session recovery and notifications on `acta daemon` startup.
- Chunked map-reduce LLM summarization in `internal/llm` for long transcripts exceeding `llm_max_chars`, extracting per-chunk items with overlap and synthesizing a deduplicated final `Summary` instead of omitting middle content.
- Additional unit test suites for ASR diarization/LID parsing, LLM map-reduce chunking, mono audio archiving, clean no-LLM folders, and persistent spool recovery.
- Bilingual English-first / Spanish-secondary support:
  - English CLI messages, logs, desktop notifications, installer output, and documentation (`README.md`, `AGENTS.md`, `CHANGELOG.md`), with Spanish documentation in `README.es.md`.
  - Configurable `summary_language` (`en` default, `es` secondary, or `auto`) and `--lang en|es` flag in `acta init` and `deploy/install.sh` to select English (`transcript.md`, `minutes.md`) or Spanish (`transcripcion.md`, `acuerdos.md`) output templates and LLM prompts.
- Recording consent & responsible-use notice in `README.md` and `README.es.md`, plus explicit `acta pause` reminder in default recording-start notifications.
- SHA-256 checksum verification and immutable revision pinning for all downloads in `deploy/install.sh` (`CrispASR` release archive and Hugging Face GGUF commits).
- Hardened installer checks in `deploy/install.sh`: refuses execution as `root`/`sudo`, enforces Linux `x86_64`, validates that all target and temporary paths stay strictly inside `$HOME`, enforces HTTPS/TLS 1.2+ on redirects, verifies `crispasr` shared-library readiness (`libvulkan.so.1`), and performs atomic binary/model installation.
- Service hardening in `deploy/acta.service` (`NoNewPrivileges=yes`, `UMask=0077`).
- Expanded `.gitignore` for additional audio/video formats, `.env`, logs, `/dist/`, and local AI agent folders.

### Changed
- Session folders no longer create an empty placeholder `minutes.md` / `acuerdos.md` when no local LLM server responds; only `transcript.md` (`transcripcion.md`) and `README.md` are written until an LLM generates real minutes (or `acta summarize <folder>` is executed).
- Active recording segments and pre-processing `.opus` files now live under `${XDG_DATA_HOME:-$HOME/.local/share}/acta/spool` instead of `/tmp` so sudden power loss or reboots do not discard captured audio.
- `acta init` now accepts `--lang auto`, `--diarize`, `--archive-mono`, `--extra-apps`, and `--gpu-backend` flags.
- Default configuration language changed to English (`asr_language: "en"`, `summary_language: "en"`, `speaker_self: "Me"`, `speaker_remote: "Participants"`), while preserving automatic fallback to `asr_language` when loading legacy config files without `summary_language`.
- LLM JSON schema keys standardized to English (`slug`, `title`, `executive_summary`, `action_items`, `topics_discussed`, `agreements`, `open_questions`, `participants`) across both English and Spanish prompts.
- `acta summarize <folder>` now accepts either `transcript.md` or `transcripcion.md` in existing session folders.
- `deploy/install.sh` now builds with `-buildvcs=false` for read-only/cross-UID checkouts, restarts `acta.service` on re-install, and degrades gracefully with manual activation instructions when no `systemd --user` session bus is active (e.g., containers or headless SSH).

### Fixed
- Fixed zombie `notify-send` child processes in `internal/notify/notify.go` by reaping spawned notification commands asynchronously with `cmd.Wait()`.
- Fixed live PipeWire recording on FFmpeg 9+ by removing the deprecated input `-thread_queue_size` flag from `internal/recorder/recorder.go`.
- Fixed argument parsing in `deploy/install.sh` when `--profile` is passed without a value.
- Fixed potential partial/corrupted model files in `deploy/install.sh` by downloading into a temporary directory inside `$HOME/.cache/acta` and verifying SHA-256 before moving into place.

### Removed
- Removed mutable `/resolve/main/` Hugging Face download URLs and temporary writes to `/tmp` from `deploy/install.sh`.

## [0.1.0] - 2026-12-16

### Added
- Initial release of `acta` (*Acta, non verba*) as a single-binary, zero-dependency Go CLI and daemon (`CGO_ENABLED=0`) for Linux with PipeWire.
- Event-driven call detection via `pw-dump -m` with start debounce (`5s`), reconnect grace window (`45s`), short-session discard (`<60s`), and automatic audio device hot-swap relinking.
- Audio-only stereo `.opus` capture separating Left (local microphone) and Right (remote call monitor) channels.
- Real-time RMS/dBFS signal telemetry with desktop alerts for muted/dead microphone, silent remote start, prolonged channel asymmetry, and dead-air auto-stop.
- Decoupled sequential post-session pipeline integrating offline ASR (`CrispASR` + Cohere Transcribe 2 / Nano GGUF) and local OpenAI-compatible LLM summarization (`Ollama`, `vLLM`, `llama-server`), with graceful degradation when no LLM server is reachable.
- CLI commands: `init`, `doctor`, `daemon`, `status`, `pause`, `resume`, `stop`, `import`, `summarize`, and `version`.
- `desktop` and `laptop` configuration profiles stored under XDG directories (`~/.config/acta/config.json`).
- User-level `systemd` unit (`deploy/acta.service`) and automated installer (`deploy/install.sh`).

[Unreleased]: https://github.com/ouarIT/acta/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/ouarIT/acta/releases/tag/v0.1.0
