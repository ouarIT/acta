# acta

**English** | [Español](README.es.md)

> ***Acta, non verba*** — *Deeds, not words.*

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3%2B-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

> [!NOTE]
> **Beta status (0.x):** This is pre-1.0 software; CLI flags, output file names, and `~/.config/acta/config.json` fields may change between minor releases.

**`acta`** is a lightweight, single-binary Go daemon and CLI (zero external Go dependencies) for Linux with **PipeWire**. It automatically captures audio-only video calls (browsers, Teams, Google Meet, Zoom, Slack) and turns them into timestamped transcripts and structured Markdown meeting minutes **100% locally and privately** — no intrusive meeting bots, no screen capture, and no cloud uploads.

> [!IMPORTANT]
> **Automatic Recording & Consent Notice:** `acta` runs as a background daemon that records call audio automatically. **You are solely responsible** for informing participants and complying with applicable privacy, wiretapping, and recording-consent laws (including two-party / all-party consent jurisdictions) and workplace policies before recording any conversation. Desktop recording notifications are **enabled by default** (`notifications_enabled: true`) so you are alerted whenever recording starts; use `acta pause [duration]` to pause automatic capture at any time.

---

## Key Features

- **100% automatic PipeWire detection:** watches audio graph events (`pw-dump -m`) and starts recording when an allowed app activates both microphone and audio playback (ignoring passive music or video playback — see [Known Limitations](#known-limitations) for the open-microphone caveat).
- **Audio-only with stereo channel separation & optional local diarization:** records compact stereo `.opus` (**Left** = your microphone, **Right** = remote call audio) for clean attribution and per-channel telemetry. Optionally (`asr_diarize: true`), separates remote participants into session-scoped anonymous labels (`Me / Speaker 1 / Speaker 2` or `Yo / Hablante 1 / Hablante 2`) via native GGUF Sortformer or `--diarize-speakers` — with zero persistent biometrics or voiceprint databases.
- **Comfortable audio archive:** captures and transcribes in stereo L/R internally, then mixes archived `audio/recording.opus` down to centered mono (`archive_audio_mono: true` by default) for natural headphone playback.
- **Resilient against drops, power loss, and false positives:**
  - Start debounce (`5s`) to ignore brief browser microphone permission checks.
  - Reconnect grace window (`45s`) to keep a single session across tab refreshes or brief disconnects.
  - Automatic discard of short aborted sessions (`<60s`).
  - Automatic relinking when switching Bluetooth or USB headsets mid-call.
  - Crash-safe persistent spool (`~/.local/share/acta/spool`) with automatic orphan segment recovery on daemon startup.
- **Real-time signal telemetry:** computes per-channel RMS/dBFS levels in memory and fires desktop alerts on muted/dead microphone, silent remote channel at start, prolonged channel asymmetry, or extended dead air (auto-stop).
- **Decoupled sequential post-processing:** low memory while recording (measured around 60–80 MB RSS for `acta` + `ffmpeg` in real PipeWire tests); once the call ends, it transcribes offline with **Cohere Transcribe 2 / Nano** (via `CrispASR`; the model loads in a separate process, measured at ~590 MB RSS for Nano and ~1.7 GB for q6) to produce a full timestamped `transcript.md` (or `transcripcion.md` with `--lang es`). Optionally (**beta**), if a local OpenAI-compatible LLM server (**Ollama**, **vLLM**, or `llama-server`) is running, it generates `README.md` and `minutes.md` (`acuerdos.md`) — using chunked map-reduce synthesis on long calls so middle sections are never dropped. When no LLM is reachable, `acta` keeps the session folder clean (no empty placeholder minutes file) and lets you run `acta summarize <folder>` later.
- **Bilingual defaults & optional auto language detection:** English by default, with built-in Spanish preset (`--lang es`) and automatic per-session language detection (`--lang auto` / `asr_language: "auto"` + `summary_language: "auto"`).

---

## System Requirements (Linux)

### Tested environments

- **Fedora Linux 45** (KDE Plasma, `x86_64`, PipeWire, systemd)
- **CachyOS** (KDE Plasma, `x86_64`, PipeWire, systemd)

**Experimental / untested:** Linux `aarch64` and non-`systemd` init systems (Void, Gentoo OpenRC, Artix, etc.). Other desktop environments and audio setups have not been validated yet; reports are welcome.

### Dependencies

- **PipeWire** (`pw-dump`, `pipewire-pulse` / `pactl`, optionally `wpctl`)
- **FFmpeg** (`ffmpeg` and `ffprobe` with `libopus` and `pulse` support)
- **Go 1.24+** (build requirement: `deploy/install.sh` compiles `acta` when `go` is available, otherwise reuses an existing `~/.local/bin/acta` binary; on Fedora install it with `sudo dnf install golang`)
- **Desktop notifications** (`notify-send`, recommended; enabled by default to alert whenever automatic recording starts)
- **Local ASR engine:** [CrispASR](https://github.com/CrispStrobe/CrispASR) (`libvulkan.so.1` / `vulkan-loader` runtime library) + GGUF weights for [Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) or [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano)
- **Local LLM (optional, beta — for automated minutes):** [Ollama](https://ollama.com/), [vLLM](https://github.com/vllm-project/vllm), or any local `/v1/chat/completions` server. If no LLM is reachable when a call ends, `acta` still saves the complete Markdown transcript (ready to feed into your preferred chat/LLM tool, or summarize later with `acta summarize`).

---

## Quick Installation

### Interactive wizard & automated installer (`Linux x86_64` tested; `aarch64` experimental, no root required)

`deploy/install.sh` installs strictly inside `$HOME`, pins exact release versions and commit revisions, verifies SHA-256 checksums for every download (without `curl | sh` or `sudo`), and targets `x86_64` Linux with PipeWire and `systemd --user`. Linux `aarch64` and non-`systemd` distributions (Void, Gentoo OpenRC, Artix, etc.) are **experimental and untested**. Building the `acta` binary with the installer requires **Go 1.24+** in `PATH` (on Fedora: `sudo dnf install golang`; if `go` is absent it reuses an existing `~/.local/bin/acta` binary):

```bash
chmod +x deploy/install.sh

# Interactive pure-bash setup wizard (detects hardware, distro packages, RAM, Vulkan GPU, and locale)
./deploy/install.sh

# Non-interactive automated installation (--auto is also enabled automatically when stdin is not a TTY)
./deploy/install.sh --auto --profile laptop
./deploy/install.sh --auto --profile desktop --lang es --diarize
./deploy/install.sh --auto --profile laptop --lang auto --extra-apps discord
```

### Manual build (Go 1.24+)

```bash
CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o ~/.local/bin/acta ./cmd/acta
acta init --profile desktop            # or --profile laptop [--lang es]
acta doctor
```

To enable the `systemd --user` background service:

```bash
mkdir -p ~/.config/systemd/user
cp deploy/acta.service ~/.config/systemd/user/acta.service
systemctl --user daemon-reload
systemctl --user enable --now acta.service
systemctl --user status acta.service        # check current service state
journalctl --user -u acta.service -f       # follow daemon logs
```

Useful service controls: `systemctl --user restart acta.service` after rebuilding or changing configuration, and `journalctl --user -u acta.service -n 100` to inspect recent logs.

### Testing (unit vs. live external contracts)

The default suite is hermetic and fast (fakes/fixtures for logic, FSM, property, fuzz, and race tests):

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go test -race ./...
```

To verify that external tool contracts have not drifted, run the live integration suite against the tools installed on your system:

```bash
go test -tags=integration ./...
```

It exercises real PipeWire (`pw-dump`, `pw-dump -m`, `pactl`, `paplay`, `parec`), real FFmpeg with production recorder arguments, real `notify-send`, and real CrispASR flags/JSON. Set `ACTA_LIVE_AUDIO=/path/to/speech.opus` to also run the full FFmpeg + CrispASR pipeline end-to-end (the sample is copied to a temporary directory and never modified). Optional overrides: `ACTA_ASR_BINARY` and `ACTA_ASR_MODEL`; tests skip with an explicit reason if a local session or asset is unavailable.

---

## Commands

| Command | Description |
|---|---|
| `acta init [--profile desktop\|laptop] [--lang en\|es\|auto] [--diarize] [--force]` | Create `~/.config/acta/config.json` (also supports `--archive-mono=false`, `--extra-apps`, `--gpu-backend`). |
| `acta doctor` | Verify PipeWire, FFmpeg, CrispASR, GGUF model, and LLM endpoints. |
| `acta daemon` | Run the automatic background daemon (managed by `systemd --user`). |
| `acta status` | Show current daemon state, Mic/Remote dBFS levels, and processing queue. |
| `acta pause [duration]` | Temporarily pause automatic recording (e.g., `acta pause 30m`). |
| `acta resume` | Resume automatic call monitoring. |
| `acta stop` | Manually stop the active recording and process it immediately. |
| `acta import <file> [--stereo-split] [--name topic]` | Transcribe and summarize an existing file (`.mp4`, `.opus`, `.wav`, `.mp3`). |
| `acta summarize <folder>` | Generate or regenerate `README.md` and minutes in an existing folder. |
| `acta version` | Print version and license information. |

---

## Known Limitations

- **Browser with an open microphone stream can be detected as a call.** Detection requires a running audio input *and* a running audio output from the same app listed in `allowed_apps`. If a browser keeps a microphone stream open (for example, a tab with microphone permission left active) while playing a video, it is indistinguishable from a WebRTC call and a recording starts. Workaround: close the tab holding the microphone, run `acta pause`, or remove the app from `allowed_apps`. Planned fix: require real audio activity on the input stream before recording.

---

## Reporting Bugs

Please open an issue at [github.com/ouarIT/acta/issues](https://github.com/ouarIT/acta/issues).

To help diagnose the problem, include:

- The output of `acta doctor`.
- Recent daemon logs: `journalctl --user -u acta.service -n 200 --no-pager`.
- `acta version`, your Linux distribution and desktop environment, and versions of PipeWire, FFmpeg, and CrispASR.
- Clear reproduction steps (which app was in `allowed_apps`, whether audio was muted, etc.).

**Do not attach audio recordings, transcripts, participant names, or other sensitive data.** Redact usernames and personal paths from `acta doctor` and journal logs before posting.

---

## Personal Configuration

Configuration lives outside the repository at `~/.config/acta/config.json`. Key settings include:

- `asr_language` and `summary_language`: ISO-639-1 language codes (`"en"` default, `"es"` Spanish) or `"auto"` for automatic per-session language detection via CrispASR probe LID.
- `asr_diarize` and `asr_diarize_model_path`: enable optional local speaker diarization (`false` by default). Uses NVIDIA Nemotron-3-Diarization (Sortformer GGUF) when `asr_diarize_model_path` is set, or session-scoped anonymous `--diarize-speakers` when empty — never persistent biometrics.
- `speaker_self` and `speaker_remote`: speaker labels for Left/Right channels (`"Me"` / `"Participants"` by default).
- `notifications_enabled`: `true` by default — displays desktop notifications whenever automatic recording starts/stops or signal issues occur.
- `keep_audio` and `archive_audio_mono`: `keep_audio: true` retains the `.opus` recording in `audio/`; `archive_audio_mono: true` (default) mixes archived audio down to centered mono after stereo L/R transcription (`false` preserves the original stereo L/R file).
- `output_dir`: target directory (defaults to `$XDG_DOCUMENTS_DIR/acta`). Active recordings are spooled in `${XDG_DATA_HOME:-~/.local/share}/acta/spool` for crash safety.
- `llm_endpoints` and `llm_max_chars`: ordered list of local or private-LAN OpenAI-compatible servers; transcripts longer than `llm_max_chars` are summarized via chunked map-reduce synthesis.

---

## Changelog & Versioning

`acta` follows [Semantic Versioning](https://semver.org/) and [Keep a Changelog](CHANGELOG.md). While on `0.x` releases, CLI options and configuration fields may evolve before `1.0.0`.

---

## Recording Consent & Responsible Use

`acta` is a personal local-privacy and productivity tool that automatically records call audio when running in daemon mode.

- **Consent & legal compliance:** Each user is solely responsible for notifying call participants and obtaining any consent required by applicable local/national recording, wiretapping, and privacy laws (including two-party / all-party consent jurisdictions) as well as organizational policies before recording conversations.
- **Default recording notification:** By default (`notifications_enabled: true`), `acta` sends a desktop notification whenever automatic recording starts or stops so capture never happens silently without your awareness.
- **Quick opt-out:** Run `acta pause` (or `acta pause 30m`) before sensitive or private calls to temporarily disable automatic recording, or `acta stop` to end an active recording immediately.

---

## License & Third-Party Components

Distributed under the **GNU General Public License v3.0 or later (`GPL-3.0-or-later`)**. See [LICENSE](LICENSE) for the full verbatim text of the GNU GPL v3.0.

This repository does not redistribute third-party binaries or model weights; installation and runtime invoke independent external components under their own licenses:

| External Component | License | Source |
|---|---|---|
| **CrispASR** | MIT | [CrispStrobe/CrispASR](https://github.com/CrispStrobe/CrispASR) |
| **Cohere Transcribe 2 / Nano** (base models) | Apache-2.0 | [CohereLabs/cohere-transcribe-2.0](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) / [cohere-transcribe-2.0-nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano) |
| **Cohere Transcribe 2 / Nano GGUF** (quantized weights) | Apache-2.0 | [cstr/cohere-transcribe-2.0-GGUF](https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF) / [cohere-transcribe-2.0-nano-GGUF](https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF) |
| **NVIDIA Nemotron-3-Diarization GGUF** (optional Sortformer diarization) | OpenMDW-1.1 | [nvidia/Nemotron-3-Diarization](https://huggingface.co/nvidia/Nemotron-3-Diarization) |
| **PipeWire** & **FFmpeg** | MIT / LGPL / GPL (invoked as system subprocesses) | Linux system packages |

License metadata verified against the upstream Hugging Face model cards (Cohere Transcribe 2 / Nano and `cstr` GGUF repositories: Apache-2.0; NVIDIA Nemotron-3-Diarization: OpenMDW-1.1) and the CrispASR repository LICENSE (MIT) on 2026-12-16.

Copyright (C) 2026 Orlando Aguilar
