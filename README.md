# acta

**English** | [Español](README.es.md)

> ***Acta, non verba*** — *Deeds, not words.*

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3%2B-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

**`acta`** is a lightweight, single-binary Go daemon and CLI (zero external Go dependencies) for Linux with **PipeWire**. It automatically captures audio-only video calls (browsers, Teams, Google Meet, Zoom, Slack) and turns them into timestamped transcripts and structured Markdown meeting minutes **100% locally and privately** — no intrusive meeting bots, no screen capture, and no cloud uploads.

> [!IMPORTANT]
> **Automatic Recording & Consent Notice:** `acta` runs as a background daemon that records call audio automatically. **You are solely responsible** for informing participants and complying with applicable privacy, wiretapping, and recording-consent laws (including two-party / all-party consent jurisdictions) and workplace policies before recording any conversation. Desktop recording notifications are **enabled by default** (`notifications_enabled: true`) so you are alerted whenever recording starts; use `acta pause [duration]` to pause automatic capture at any time.

---

## Key Features

- **100% automatic PipeWire detection:** watches audio graph events (`pw-dump -m`) and starts recording when an allowed app activates both microphone and audio playback (ignoring passive music or video playback).
- **Audio-only with stereo channel separation:** records compact stereo `.opus` (**Left** = your microphone, **Right** = remote call audio), providing clean attribution between you and remote participants without video capture or heavy diarization.
- **Resilient against drops and false positives:**
  - Start debounce (`5s`) to ignore brief browser microphone permission checks.
  - Reconnect grace window (`45s`) to keep a single session across tab refreshes or brief disconnects.
  - Automatic discard of short aborted sessions (`<60s`).
  - Automatic relinking when switching Bluetooth or USB headsets mid-call.
- **Real-time signal telemetry:** computes per-channel RMS/dBFS levels in memory and fires desktop alerts on muted/dead microphone, silent remote channel at start, prolonged channel asymmetry, or extended dead air (auto-stop).
- **Decoupled sequential post-processing:** uses ~15 MB RAM while recording; once the call ends, transcribes offline with **Cohere Transcribe 2 / Nano** (via `CrispASR`) to produce a full timestamped `transcript.md` (or `transcripcion.md` with `--lang es`). Optionally (**beta**), if a local OpenAI-compatible LLM server (**Ollama**, **vLLM**, or `llama-server`) is running, it also generates `README.md` and `minutes.md` (`acuerdos.md`).
- **Bilingual defaults (English primary, Spanish secondary):** English by default, with built-in Spanish preset (`--lang es`) for ASR, speaker labels, LLM summary prompts, and Markdown output.

---

## System Requirements (Linux)

- **PipeWire** (`pw-dump`, `pipewire-pulse` / `pactl`, optionally `wpctl`)
- **FFmpeg** (`ffmpeg` and `ffprobe` with `libopus` and `pulse` support)
- **Desktop notifications** (`notify-send`, recommended; enabled by default to alert whenever automatic recording starts)
- **Local ASR engine:** [CrispASR](https://github.com/CrispStrobe/CrispASR) (`libvulkan.so.1` / `vulkan-loader` runtime library) + GGUF weights for [Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) or [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano)
- **Local LLM (optional, beta — for automated minutes):** [Ollama](https://ollama.com/), [vLLM](https://github.com/vllm-project/vllm), or any local `/v1/chat/completions` server. If no LLM is reachable when a call ends, `acta` still saves the complete Markdown transcript (ready to feed into your preferred chat/LLM tool, or summarize later with `acta summarize`).

---

## Quick Installation

### Automated installer (`Linux x86_64`, no root required)

`deploy/install.sh` installs strictly inside `$HOME`, pins exact release versions and commit revisions, and verifies SHA-256 checksums for every download (without `curl | sh` or `sudo`):

```bash
chmod +x deploy/install.sh

# Lightweight laptop profile (Cohere Transcribe 2 Nano 450M + local Ollama, English)
./deploy/install.sh --profile laptop

# Discrete GPU desktop profile (Cohere Transcribe 2 2B + Vulkan, English)
./deploy/install.sh --profile desktop

# Optional: initialize with Spanish ASR, labels, and Markdown templates
./deploy/install.sh --profile laptop --lang es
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
```

---

## Commands

| Command | Description |
|---|---|
| `acta init [--profile desktop\|laptop] [--lang en\|es] [--force]` | Create `~/.config/acta/config.json`. |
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

## Personal Configuration

Configuration lives outside the repository at `~/.config/acta/config.json`. Key settings include:

- `asr_language` and `summary_language`: ISO-639-1 language codes (`"en"` by default; `"es"` switches ASR, prompts, and generated Markdown files to Spanish).
- `speaker_self` and `speaker_remote`: speaker labels for Left/Right channels (`"Me"` / `"Participants"` by default).
- `notifications_enabled`: `true` by default — displays desktop notifications whenever automatic recording starts/stops or signal issues occur.
- `keep_audio`: `true` retains the compressed `.opus` recording in `audio/`; `false` deletes it after saving Markdown files.
- `output_dir`: target directory (defaults to `$XDG_DOCUMENTS_DIR/acta`).
- `llm_endpoints`: ordered list of local or private-LAN OpenAI-compatible servers.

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
| **PipeWire** & **FFmpeg** | MIT / LGPL / GPL (invoked as system subprocesses) | Linux system packages |

Copyright (C) 2026 Orlando Aguilar — `orlando.aguilar@ouarit.com`
