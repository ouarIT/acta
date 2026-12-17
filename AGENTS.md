# AGENTS.md — Architecture & Contribution Guide for `acta`

> ***Acta, non verba*** — *Deeds, not words.*

This file defines the goals, design principles, and contribution rules for coding agents and human contributors working on **`acta`**.

---

## 1. Project Purpose

**`acta`** is an independent personal free-software project (**GPL-3.0-or-later**) providing a lightweight, single-binary Go daemon and CLI for Linux systems running **PipeWire**. Its goal is to capture audio-only calls or meetings, monitor signal health in real time, and produce transcripts and structured Markdown meeting minutes **100% locally**, without intrusive bots or cloud dependencies.

---

## 2. Technical Goals

1. **Single binary with zero external Go dependencies:**
   - Use exclusively the Go standard library (`CGO_ENABLED=0`) to produce a portable executable across `x86_64` Linux distributions.
   - Maintain minimal idle memory and CPU usage when running as a user service (`systemd --user`).
2. **Reactive, strictly audio-only capture:**
   - Detect active call sessions by listening to PipeWire events (`pw-dump -m`) without unnecessary polling or false positives from passive media playback.
   - Record audio-only stereo with split channels (Left = local microphone; Right = remote call audio monitor), avoiding screen or video capture.
   - Support an initial debounce window, reconnect grace window, automatic discard of overly brief sessions, and automatic relinking on audio device hot-swaps.
3. **Active signal-loss telemetry:**
   - Analyze RMS/dBFS levels for both channels in memory and send desktop notifications on muted/digital-zero microphone, missing initial remote audio, prolonged channel asymmetry, or extended total inactivity (auto-stop).
4. **Decoupled, 100% local post-session processing:**
   - Run transcription and summarization sequentially after capture ends, prioritizing local open-source engines (CLI ASR with local quantized models and OpenAI-compatible HTTP LLM APIs).
   - Degrade gracefully when no LLM server is reachable: always save the full transcript and allow generating minutes later.
5. **Portable configuration profiles & language support:**
   - Support distinct hardware profiles (e.g., `desktop` with Vulkan GPU acceleration and lightweight `laptop` for CPU/iGPU) stored outside the repository under standard XDG paths (`~/.config/acta/`).
   - Keep **English** as the primary language for code, CLI output, logs, and documentation (`README.md`, `CHANGELOG.md`, `AGENTS.md`), with **Spanish** maintained as a secondary language (`README.es.md` and `--lang es` preset for ASR, prompts, and generated minutes).

---

## 3. Strict Hygiene, Privacy, Licensing & Release Rules

- **Mandatory license header:** Every new source file must include an SPDX `GPL-3.0-or-later` header and remain compatible with GNU GPL v3.0+. Never commit third-party binaries or model weights into the repository.
- **Zero personal or environment-specific data:** Never include client or organization names, internal system names, private IP addresses, hostnames, absolute user home paths, or real audio/transcript files in code, tests, comments, or documentation.
- **Clean builds:** Always compile with `CGO_ENABLED=0` and `-trimpath` so local machine paths are never embedded in binaries.
- **Changelog & SemVer:** Follow [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) (`Added`, `Changed`, `Fixed`, `Removed`) under `[Unreleased]` in `CHANGELOG.md`, using Semantic Versioning (`0.x` while CLI/config remain pre-1.0) and Conventional Commits (`feat:`, `fix:`, `docs:`, `chore:`).
- **Pre-commit verification:** Run the test suite (`go test ./...`) and confirm there are no compiled binaries, temporary audio files, or sensitive strings in the working tree. When changing external tool integrations (`pw-dump`, `ffmpeg`, `crispasr`, `notify-send`), also run the live contract suite (`go test -tags=integration ./...`; optionally set `ACTA_LIVE_AUDIO` to a local speech sample for the full pipeline test).
