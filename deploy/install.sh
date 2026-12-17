#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

set -euo pipefail

# Interactive wizard & automated installer for 'acta' on Linux (x86_64 / aarch64) with PipeWire.
# Installs strictly inside $HOME, without root privileges or 'curl | sh',
# pinning exact releases/revisions and verifying SHA-256 checksums on all downloads.
#
# Usage:
#   ./deploy/install.sh                                                       # Interactive wizard (TTY)
#   ./deploy/install.sh --auto [--profile desktop|laptop] [--lang en|es|auto] [--diarize]
#                              [--no-archive-mono] [--extra-apps app1,app2] [--no-systemd]

AUTO_MODE=0
PROFILE=""
LANG_CODE=""
DIARIZE=0
DIARIZE_SET=0
ARCHIVE_MONO=1
ARCHIVE_MONO_SET=0
EXTRA_APPS=""
ENABLE_SYSTEMD=1
SYSTEMD_SET=0

usage() {
  cat <<'EOF'
Usage: ./deploy/install.sh [options]

Modes:
  (default on TTY)           Run interactive pure-bash setup wizard
  --auto                     Non-interactive installation (auto-enabled when stdin is not a TTY)

Options:
  --profile desktop|laptop   Hardware profile (default: laptop in --auto, auto-recommended in wizard)
  --lang en|es|auto          ASR & minutes language preset (default: en in --auto, locale in wizard)
  --diarize                  Enable optional local speaker diarization (downloads Sortformer GGUF)
  --no-archive-mono          Keep stereo L/R audio in archive instead of mixing down to centered mono
  --extra-apps LIST          Comma-separated extra apps for allowed_apps (e.g. discord)
  --no-systemd               Skip installing/enabling the systemd --user service
  -h, --help                 Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --auto)
      AUTO_MODE=1
      shift
      ;;
    --profile)
      if [[ $# -lt 2 ]]; then
        echo "Error: --profile requires a value ('desktop' or 'laptop')." >&2
        exit 1
      fi
      PROFILE="$2"
      shift 2
      ;;
    --profile=*)
      PROFILE="${1#*=}"
      shift
      ;;
    --lang)
      if [[ $# -lt 2 ]]; then
        echo "Error: --lang requires a value ('en', 'es', or 'auto')." >&2
        exit 1
      fi
      LANG_CODE="$2"
      shift 2
      ;;
    --lang=*)
      LANG_CODE="${1#*=}"
      shift
      ;;
    --diarize)
      DIARIZE=1
      DIARIZE_SET=1
      shift
      ;;
    --no-diarize)
      DIARIZE=0
      DIARIZE_SET=1
      shift
      ;;
    --no-archive-mono)
      ARCHIVE_MONO=0
      ARCHIVE_MONO_SET=1
      shift
      ;;
    --archive-mono)
      ARCHIVE_MONO=1
      ARCHIVE_MONO_SET=1
      shift
      ;;
    --extra-apps)
      if [[ $# -lt 2 ]]; then
        echo "Error: --extra-apps requires a comma-separated list of app names." >&2
        exit 1
      fi
      EXTRA_APPS="$2"
      shift 2
      ;;
    --extra-apps=*)
      EXTRA_APPS="${1#*=}"
      shift
      ;;
    --no-systemd)
      ENABLE_SYSTEMD=0
      SYSTEMD_SET=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

if [[ -n "$PROFILE" && "$PROFILE" != "desktop" && "$PROFILE" != "laptop" ]]; then
  echo "Invalid profile: '$PROFILE' (use 'desktop' or 'laptop')." >&2
  exit 1
fi

if [[ -n "$LANG_CODE" && "$LANG_CODE" != "en" && "$LANG_CODE" != "es" && "$LANG_CODE" != "auto" ]]; then
  echo "Invalid language: '$LANG_CODE' (use 'en', 'es', or 'auto')." >&2
  exit 1
fi

# Security guard: never run as root / sudo
if [[ "${EUID:-$(id -u)}" -eq 0 ]]; then
  echo "Error: do not run this installer as root or with sudo." >&2
  echo "       'acta' installs exclusively inside \$HOME as an unprivileged user." >&2
  exit 1
fi

OS_NAME="$(uname -s)"
ARCH_NAME="$(uname -m)"
if [[ "$OS_NAME" != "Linux" ]]; then
  echo "Error: this installer only supports Linux (detected: ${OS_NAME}/${ARCH_NAME})." >&2
  exit 1
fi
case "$ARCH_NAME" in
  x86_64|aarch64) ;;
  *)
    echo "Error: unsupported Linux architecture '${ARCH_NAME}' (supported: x86_64, aarch64)." >&2
    exit 1
    ;;
esac

if [[ -z "${HOME:-}" || ! -d "$HOME" ]]; then
  echo "Error: HOME is not set or is not a valid directory." >&2
  exit 1
fi

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Error: required installer tool '$1' was not found in PATH." >&2
    exit 1
  fi
}

# Core installer prerequisites (systemctl is optional for non-systemd distros)
for cmd in curl tar sha256sum mktemp realpath install; do
  require_cmd "$cmd"
done

HOME_CANON="$(realpath -m -s "$HOME")"
if [[ "$HOME_CANON" == "/" ]]; then
  echo "Error: HOME resolves to '/' — aborting for safety." >&2
  exit 1
fi

assert_inside_home() {
  local label="$1"
  local target="$2"
  if [[ "$target" != /* ]]; then
    echo "Error: $label ('$target') must be an absolute path inside \$HOME." >&2
    exit 1
  fi
  local canon
  canon="$(realpath -m -s "$target")"
  if [[ "$canon" != "$HOME_CANON"/* ]]; then
    echo "Error: $label ('$target' -> '$canon') is outside \$HOME ('$HOME_CANON'). Aborting." >&2
    exit 1
  fi
}

# Pinned versions, commit revisions, and SHA-256 checksums
CRISPASR_VER="v0.8.60"
if [[ "$ARCH_NAME" == "x86_64" ]]; then
  CRISPASR_ARCHIVE="crispasr-linux-x86_64-vulkan.tar.gz"
  CRISPASR_ARCHIVE_DIR="crispasr-linux-x86_64-vulkan"
  CRISPASR_SHA256="eb41ae6b455bce01e4e238260b29c3697b9e0c0e65af4b2e97856cc17abb8ab5"
  CRISPASR_NEEDS_VULKAN=1
  DEFAULT_GPU_BACKEND=""
else
  CRISPASR_ARCHIVE="crispasr-linux-arm64.tar.gz"
  CRISPASR_ARCHIVE_DIR="crispasr-linux-arm64"
  CRISPASR_SHA256="187aab59f04cffca9891bbe28a9daa585a9bc4b806ed19d13753cb333187e6b7"
  CRISPASR_NEEDS_VULKAN=0
  DEFAULT_GPU_BACKEND="cpu"
fi
CRISPASR_URL="https://github.com/CrispStrobe/CrispASR/releases/download/${CRISPASR_VER}/${CRISPASR_ARCHIVE}"

MODEL_DESKTOP_FILE="cohere-transcribe-2-q6_k.gguf"
MODEL_DESKTOP_REV="22225efed010d41d55c7b6e188111088fab07be4"
MODEL_DESKTOP_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF/resolve/${MODEL_DESKTOP_REV}/${MODEL_DESKTOP_FILE}"
MODEL_DESKTOP_SHA256="ec82474c15aaa0b071b58fdb94fb989224fd4d44b1916dbcd0038b8d11a35fc9"

MODEL_LAPTOP_FILE="cohere-transcribe-2-nano-q8_0.gguf"
MODEL_LAPTOP_REV="e6ea048e799a67d0d41085ccb48d72f34a6aaecb"
MODEL_LAPTOP_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF/resolve/${MODEL_LAPTOP_REV}/${MODEL_LAPTOP_FILE}"
MODEL_LAPTOP_SHA256="190d17c4cc5eb57cea55d4b8dae41ec1c033c6f7e8a7bd1efcd526d0cc4e9037"

DIARIZE_MODEL_FILE="Nemotron-3-Diarization.q8_0.gguf"
DIARIZE_MODEL_REV="52a432672732425e4c19765b9fec9b5810e6f4ba"
DIARIZE_MODEL_URL="https://huggingface.co/nvidia/Nemotron-3-Diarization/resolve/${DIARIZE_MODEL_REV}/${DIARIZE_MODEL_FILE}"
DIARIZE_MODEL_SHA256="08456d9e22cd9a323c0364d98375f3746d6e68507ebb705cd46438c534c7a3a1"

DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
CACHE_HOME="${XDG_CACHE_HOME:-$HOME/.cache}"

OPT_DIR="$DATA_HOME/acta/crispasr"
BIN_DIR="$HOME/.local/bin"
MODELS_DIR="$DATA_HOME/acta/models"
SPOOL_DIR="$DATA_HOME/acta/spool"
CONFIG_FILE="$CONFIG_HOME/acta/config.json"
SYSTEMD_DIR="$CONFIG_HOME/systemd/user"
TMP_PARENT="$CACHE_HOME/acta"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

assert_inside_home "OPT_DIR" "$OPT_DIR"
assert_inside_home "BIN_DIR" "$BIN_DIR"
assert_inside_home "MODELS_DIR" "$MODELS_DIR"
assert_inside_home "SPOOL_DIR" "$SPOOL_DIR"
assert_inside_home "CONFIG_FILE" "$CONFIG_FILE"
assert_inside_home "SYSTEMD_DIR" "$SYSTEMD_DIR"
assert_inside_home "TMP_PARENT" "$TMP_PARENT"

if ! command -v go >/dev/null 2>&1 && [[ ! -x "$BIN_DIR/acta" ]]; then
  echo "Error: 'go' was not found in PATH and no existing binary was found at $BIN_DIR/acta." >&2
  echo "       Install Go 1.24+ (for example on Fedora: sudo dnf install golang) or place an existing acta binary at $BIN_DIR/acta." >&2
  exit 1
fi

# --- Hardware, Distro & Runtime Dependency Detection ---

DISTRO_ID="unknown"
DISTRO_ID_LIKE=""
DISTRO_PRETTY="Linux"
PKG_MANAGER="unknown"
RAM_GB=0
HAS_LIBVULKAN=0
HAS_VULKAN_GPU=0
HAS_SYSTEMCTL=0
DETECTED_LOCALE="en"
RECOMMENDED_PROFILE="laptop"

detect_distro() {
  if [[ -r /etc/os-release ]]; then
    local line key val
    while IFS= read -r line; do
      [[ "$line" == *=* ]] || continue
      key="${line%%=*}"
      val="${line#*=}"
      val="${val%\"}"
      val="${val#\"}"
      val="${val%\'}"
      val="${val#\'}"
      case "$key" in
        ID) DISTRO_ID="${val,,}" ;;
        ID_LIKE) DISTRO_ID_LIKE="${val,,}" ;;
        PRETTY_NAME) DISTRO_PRETTY="$val" ;;
      esac
    done < /etc/os-release
  fi

  local combined=" ${DISTRO_ID} ${DISTRO_ID_LIKE} "
  if [[ "$combined" == *" arch "* || "$combined" == *" manjaro "* || "$combined" == *" endeavouros "* || "$combined" == *" cachyos "* || "$combined" == *" artix "* ]]; then
    PKG_MANAGER="pacman"
  elif [[ "$combined" == *" fedora "* || "$combined" == *" rhel "* || "$combined" == *" centos "* || "$combined" == *" rocky "* || "$combined" == *" alma "* ]]; then
    PKG_MANAGER="dnf"
  elif [[ "$combined" == *" debian "* || "$combined" == *" ubuntu "* || "$combined" == *" linuxmint "* || "$combined" == *" pop "* ]]; then
    PKG_MANAGER="apt"
  elif [[ "$combined" == *" suse "* || "$combined" == *" opensuse "* ]]; then
    PKG_MANAGER="zypper"
  elif command -v pacman >/dev/null 2>&1; then
    PKG_MANAGER="pacman"
  elif command -v dnf >/dev/null 2>&1; then
    PKG_MANAGER="dnf"
  elif command -v apt-get >/dev/null 2>&1; then
    PKG_MANAGER="apt"
  elif command -v zypper >/dev/null 2>&1; then
    PKG_MANAGER="zypper"
  fi
}

has_libvulkan() {
  if command -v ldconfig >/dev/null 2>&1 && ldconfig -p 2>/dev/null | grep -q 'libvulkan\.so\.1'; then
    return 0
  fi
  local p
  for p in \
    /usr/lib/libvulkan.so.1 \
    /usr/lib64/libvulkan.so.1 \
    /usr/lib/x86_64-linux-gnu/libvulkan.so.1 \
    /usr/lib/aarch64-linux-gnu/libvulkan.so.1; do
    if [[ -r "$p" ]]; then
      return 0
    fi
  done
  return 1
}

detect_hardware() {
  if [[ -r /proc/meminfo ]]; then
    local mem_kb
    mem_kb="$(awk '/^MemTotal:/ {print $2; exit}' /proc/meminfo 2>/dev/null || echo 0)"
    if [[ "$mem_kb" =~ ^[0-9]+$ && "$mem_kb" -gt 0 ]]; then
      RAM_GB=$(( (mem_kb + 524288) / 1048576 ))
    fi
  fi

  if has_libvulkan; then
    HAS_LIBVULKAN=1
  fi

  if [[ "$HAS_LIBVULKAN" -eq 1 ]]; then
    if command -v vulkaninfo >/dev/null 2>&1 && vulkaninfo --summary 2>/dev/null | grep -qiE 'PHYSICAL_DEVICE_TYPE_DISCRETE_GPU|deviceType.*DISCRETE'; then
      HAS_VULKAN_GPU=1
    elif compgen -G "/dev/dri/renderD*" >/dev/null; then
      HAS_VULKAN_GPU=1
    fi
  fi

  if command -v systemctl >/dev/null 2>&1; then
    HAS_SYSTEMCTL=1
  fi

  local raw_locale="${LC_ALL:-${LC_MESSAGES:-${LANG:-en}}}"
  if [[ "${raw_locale,,}" == es* ]]; then
    DETECTED_LOCALE="es"
  else
    DETECTED_LOCALE="en"
  fi

  if [[ "$ARCH_NAME" == "x86_64" && "$HAS_VULKAN_GPU" -eq 1 && "$RAM_GB" -ge 12 ]]; then
    RECOMMENDED_PROFILE="desktop"
  else
    RECOMMENDED_PROFILE="laptop"
  fi
}

MISSING_TOOLS=()
check_runtime_tools() {
  MISSING_TOOLS=()
  local t
  for t in pw-dump pactl ffmpeg ffprobe notify-send; do
    if ! command -v "$t" >/dev/null 2>&1; then
      MISSING_TOOLS+=("$t")
    fi
  done
  if ! command -v go >/dev/null 2>&1; then
    MISSING_TOOLS+=("go")
  fi
  if [[ "$CRISPASR_NEEDS_VULKAN" -eq 1 && "$HAS_LIBVULKAN" -eq 0 ]]; then
    MISSING_TOOLS+=("libvulkan.so.1")
  fi
}

print_missing_tools_hint() {
  [[ "${#MISSING_TOOLS[@]}" -gt 0 ]] || return 0
  echo ""
  echo "  Missing runtime/build system tools: ${MISSING_TOOLS[*]}"
  local -a pkgs=()
  local item
  for item in "${MISSING_TOOLS[@]}"; do
    case "$PKG_MANAGER:$item" in
      pacman:go)             pkgs+=("go") ;;
      pacman:pw-dump)        pkgs+=("pipewire") ;;
      pacman:pactl)          pkgs+=("libpulse" "pipewire-pulse") ;;
      pacman:ffmpeg|pacman:ffprobe) pkgs+=("ffmpeg") ;;
      pacman:notify-send)    pkgs+=("libnotify") ;;
      pacman:libvulkan.so.1) pkgs+=("vulkan-icd-loader") ;;

      dnf:go)                pkgs+=("golang") ;;
      dnf:pw-dump)           pkgs+=("pipewire-utils") ;;
      dnf:pactl)             pkgs+=("pulseaudio-utils" "pipewire-pulseaudio") ;;
      dnf:ffmpeg|dnf:ffprobe) pkgs+=("ffmpeg-free") ;;
      dnf:notify-send)       pkgs+=("libnotify") ;;
      dnf:libvulkan.so.1)    pkgs+=("vulkan-loader") ;;

      apt:go)                pkgs+=("golang-go") ;;
      apt:pw-dump)           pkgs+=("pipewire-bin") ;;
      apt:pactl)             pkgs+=("pulseaudio-utils" "pipewire-pulse") ;;
      apt:ffmpeg|apt:ffprobe) pkgs+=("ffmpeg") ;;
      apt:notify-send)       pkgs+=("libnotify-bin") ;;
      apt:libvulkan.so.1)    pkgs+=("libvulkan1") ;;

      zypper:go)             pkgs+=("go") ;;
      zypper:pw-dump)        pkgs+=("pipewire-tools") ;;
      zypper:pactl)          pkgs+=("pulseaudio-utils" "pipewire-pulseaudio") ;;
      zypper:ffmpeg|zypper:ffprobe) pkgs+=("ffmpeg") ;;
      zypper:notify-send)    pkgs+=("libnotify-tools") ;;
      zypper:libvulkan.so.1) pkgs+=("libvulkan1") ;;
    esac
  done

  # Deduplicate packages preserving order (safe with set -u on empty arrays)
  local -a uniq_pkgs=()
  local p u seen
  if [[ "${#pkgs[@]}" -gt 0 ]]; then
    for p in "${pkgs[@]}"; do
      seen=0
      for u in ${uniq_pkgs[@]+"${uniq_pkgs[@]}"}; do
        if [[ "$u" == "$p" ]]; then
          seen=1
          break
        fi
      done
      if [[ "$seen" -eq 0 ]]; then
        uniq_pkgs+=("$p")
      fi
    done
  fi

  if [[ "${#uniq_pkgs[@]}" -gt 0 ]]; then
    echo "  Suggested install command (copy & run separately; this installer never runs sudo):"
    case "$PKG_MANAGER" in
      pacman) echo "    sudo pacman -S --needed ${uniq_pkgs[*]}" ;;
      dnf)    echo "    sudo dnf install ${uniq_pkgs[*]}" ;;
      apt)    echo "    sudo apt update && sudo apt install -y ${uniq_pkgs[*]}" ;;
      zypper) echo "    sudo zypper install ${uniq_pkgs[*]}" ;;
    esac
  else
    echo "  Install the missing tools using your distribution's package manager."
  fi
}

detect_distro
detect_hardware
check_runtime_tools

# Automatically switch to non-interactive mode if stdin is not a TTY
if [[ ! -t 0 ]]; then
  AUTO_MODE=1
fi

if [[ "$HAS_SYSTEMCTL" -eq 0 ]]; then
  ENABLE_SYSTEMD=0
fi

# --- Interactive Pure-Bash Wizard ---

run_wizard() {
  echo "============================================================"
  echo "  acta — Local Meeting Recorder & Summarizer Setup Wizard"
  echo "  Acta, non verba (GPL-3.0-or-later, 100% local, no root)"
  echo "============================================================"
  echo ""
  echo "Detected system:"
  echo "  Distro       : $DISTRO_PRETTY ($PKG_MANAGER)"
  echo "  Architecture : $ARCH_NAME"
  echo "  Memory       : ${RAM_GB} GB RAM"
  if [[ "$CRISPASR_NEEDS_VULKAN" -eq 1 ]]; then
    if [[ "$HAS_VULKAN_GPU" -eq 1 ]]; then
      echo "  Vulkan GPU   : available (libvulkan.so.1 + DRI render node)"
    elif [[ "$HAS_LIBVULKAN" -eq 1 ]]; then
      echo "  Vulkan GPU   : loader present, no discrete GPU detected (CPU fallback)"
    else
      echo "  Vulkan GPU   : libvulkan.so.1 not found"
    fi
  else
    echo "  ASR Backend  : CPU (native aarch64 build)"
  fi
  echo "  Locale       : ${LANG:-en} (default preset: $DETECTED_LOCALE)"
  if [[ "$HAS_SYSTEMCTL" -eq 1 ]]; then
    echo "  Init system  : systemd (systemctl found)"
  else
    echo "  Init system  : non-systemd (manual daemon startup)"
  fi

  if [[ "${#MISSING_TOOLS[@]}" -eq 0 ]]; then
    echo "  Runtime/build deps : all OK (go, pw-dump, pactl, ffmpeg, ffprobe, notify-send)"
  else
    print_missing_tools_hint
  fi

  echo ""
  local default_prof="${PROFILE:-$RECOMMENDED_PROFILE}"
  local ans=""
  echo "1) Hardware profile:"
  echo "   [1] laptop  — Cohere Transcribe 2 Nano 450M (~504 MB, fast on CPU/iGPU)"
  echo "   [2] desktop — Cohere Transcribe 2 2B (~1.8 GB, best accuracy on discrete GPU)"
  read -r -p "Choose profile [laptop/desktop] (default: ${default_prof}): " ans
  case "${ans,,}" in
    "" ) PROFILE="$default_prof" ;;
    1|laptop) PROFILE="laptop" ;;
    2|desktop) PROFILE="desktop" ;;
    *)
      echo "Invalid selection '${ans}', using '${default_prof}'."
      PROFILE="$default_prof"
      ;;
  esac

  echo ""
  local default_lang="${LANG_CODE:-$DETECTED_LOCALE}"
  echo "2) Default language (ASR, speaker labels, prompts & Markdown):"
  echo "   en   — English"
  echo "   es   — Español"
  echo "   auto — Automatic language detection per recording"
  read -r -p "Choose language [en/es/auto] (default: ${default_lang}): " ans
  case "${ans,,}" in
    "" ) LANG_CODE="$default_lang" ;;
    en|es|auto) LANG_CODE="${ans,,}" ;;
    *)
      echo "Invalid selection '${ans}', using '${default_lang}'."
      LANG_CODE="$default_lang"
      ;;
  esac

  echo ""
  local default_diar="n"
  if [[ "$DIARIZE_SET" -eq 1 && "$DIARIZE" -eq 1 ]]; then
    default_diar="y"
  fi
  echo "3) Optional local speaker diarization (Speaker 1/2 or Hablante 1/2):"
  echo "   Downloads NVIDIA Nemotron-3-Diarization GGUF (~107 MB, SHA-256 verified)."
  echo "   Session-scoped anonymous labels only — never stores voiceprints or biometrics."
  read -r -p "Enable local speaker diarization? [y/N] (default: ${default_diar}): " ans
  case "${ans,,}" in
    "" )
      [[ "$default_diar" == "y" ]] && DIARIZE=1 || DIARIZE=0
      ;;
    y|yes|s|si) DIARIZE=1 ;;
    n|no) DIARIZE=0 ;;
    *) DIARIZE=0 ;;
  esac

  echo ""
  echo "4) Additional apps to watch in allowed_apps (optional):"
  echo "   Defaults already include browsers (Firefox, Chrome, Brave, Edge, Zen...), Teams, Zoom, Slack, Meet."
  read -r -p "Extra apps (comma-separated, e.g. discord) [leave empty for defaults]: " ans
  if [[ -n "$ans" ]]; then
    EXTRA_APPS="$ans"
  fi

  echo ""
  local default_mono="Y"
  if [[ "$ARCHIVE_MONO_SET" -eq 1 && "$ARCHIVE_MONO" -eq 0 ]]; then
    default_mono="n"
  fi
  echo "5) Centered mono audio archive (archive_audio_mono):"
  echo "   Internal recording & transcription always stay stereo L/R; archiving mixes"
  echo "   audio/recording.opus down to centered mono for comfortable headphone playback."
  read -r -p "Archive kept audio as centered mono? [Y/n] (default: ${default_mono}): " ans
  case "${ans,,}" in
    "" )
      [[ "${default_mono,,}" == "y" ]] && ARCHIVE_MONO=1 || ARCHIVE_MONO=0
      ;;
    y|yes|s|si) ARCHIVE_MONO=1 ;;
    n|no) ARCHIVE_MONO=0 ;;
    *) ARCHIVE_MONO=1 ;;
  esac

  if [[ "$HAS_SYSTEMCTL" -eq 1 ]]; then
    echo ""
    local default_sd="Y"
    if [[ "$SYSTEMD_SET" -eq 1 && "$ENABLE_SYSTEMD" -eq 0 ]]; then
      default_sd="n"
    fi
    read -r -p "6) Install and enable systemd --user background service? [Y/n] (default: ${default_sd}): " ans
    case "${ans,,}" in
      "" )
        [[ "${default_sd,,}" == "y" ]] && ENABLE_SYSTEMD=1 || ENABLE_SYSTEMD=0
        ;;
      y|yes|s|si) ENABLE_SYSTEMD=1 ;;
      n|no) ENABLE_SYSTEMD=0 ;;
      *) ENABLE_SYSTEMD=1 ;;
    esac
  else
    ENABLE_SYSTEMD=0
  fi

  local model_desc
  if [[ "$PROFILE" == "desktop" ]]; then
    model_desc="${MODEL_DESKTOP_FILE} (~1.8 GB)"
  else
    model_desc="${MODEL_LAPTOP_FILE} (~504 MB)"
  fi

  echo ""
  echo "------------------------------------------------------------"
  echo "  Installation Summary (100% inside \$HOME, SHA-256 verified)"
  echo "------------------------------------------------------------"
  echo "  Profile          : $PROFILE"
  echo "  Language         : $LANG_CODE"
  echo "  CrispASR binary  : $CRISPASR_ARCHIVE ($CRISPASR_VER) -> $BIN_DIR/crispasr"
  echo "  ASR GGUF model   : $model_desc -> $MODELS_DIR/"
  if [[ "$DIARIZE" -eq 1 ]]; then
    echo "  Diarization      : enabled ($DIARIZE_MODEL_FILE, ~107 MB)"
  else
    echo "  Diarization      : disabled"
  fi
  if [[ -n "$EXTRA_APPS" ]]; then
    echo "  Extra apps       : $EXTRA_APPS"
  fi
  if [[ "$ARCHIVE_MONO" -eq 1 ]]; then
    echo "  Audio archive    : centered mono (.opus)"
  else
    echo "  Audio archive    : original stereo L/R (.opus)"
  fi
  if [[ "$ENABLE_SYSTEMD" -eq 1 ]]; then
    echo "  systemd --user   : yes ($SYSTEMD_DIR/acta.service)"
  else
    echo "  systemd --user   : no (manual 'acta daemon')"
  fi
  echo "  Config file      : $CONFIG_FILE"
  echo "  Persistent spool : $SPOOL_DIR"
  echo "------------------------------------------------------------"
  echo ""
  read -r -p "Proceed with installation? [y/N]: " ans
  case "${ans,,}" in
    y|yes|s|si) ;;
    *)
      echo "Installation cancelled. Nothing was downloaded or modified."
      exit 0
      ;;
  esac
}

if [[ "$AUTO_MODE" -eq 1 ]]; then
  PROFILE="${PROFILE:-laptop}"
  LANG_CODE="${LANG_CODE:-en}"
  if [[ "${#MISSING_TOOLS[@]}" -gt 0 ]]; then
    echo "Notice: some runtime/build tools are missing on this system (${MISSING_TOOLS[*]})."
    print_missing_tools_hint
  fi
else
  run_wizard
fi

# --- Verified Download & Install Helpers ---

verify_sha256() {
  local file="$1"
  local expected="$2"
  local sum_out actual
  sum_out="$(sha256sum "$file")"
  actual="${sum_out%% *}"
  if [[ "$actual" != "$expected" ]]; then
    echo "Error: SHA-256 verification failed for $(basename "$file")" >&2
    echo "  Expected : $expected" >&2
    echo "  Actual   : $actual" >&2
    return 1
  fi
}

download_verified() {
  local url="$1"
  local dest="$2"
  local expected_sha="$3"

  local -a curl_opts=(
    --fail --show-error --location
    --proto '=https' --proto-redir '=https' --tlsv1.2
    --retry 3 --retry-delay 2
  )
  if [[ -t 1 ]]; then
    curl_opts+=(--progress-bar)
  else
    curl_opts+=(--silent)
  fi

  curl "${curl_opts[@]}" -o "$dest" "$url"

  if ! verify_sha256 "$dest" "$expected_sha"; then
    rm -f "$dest"
    return 1
  fi
}

install_model_verified() {
  local file="$1"
  local url="$2"
  local sha="$3"
  local dest="$MODELS_DIR/$file"

  if [[ -f "$dest" ]]; then
    echo "  Existing model found ($file); verifying SHA-256 integrity..."
    if verify_sha256 "$dest" "$sha"; then
      echo "  SHA-256 verified OK ($dest)."
      return 0
    else
      echo "  The existing file may be incomplete or modified." >&2
      echo "  Remove it manually ('rm \"$dest\"') and re-run the installer." >&2
      return 1
    fi
  fi

  local tmp_file="$TMP_DIR/$file"
  echo "  Downloading $file..."
  download_verified "$url" "$tmp_file" "$sha"
  mv -f "$tmp_file" "$dest"
  echo "  SHA-256 verified OK -> $dest"
}

mkdir -p "$OPT_DIR" "$BIN_DIR" "$MODELS_DIR" "$SPOOL_DIR" "$TMP_PARENT"
chmod 0700 "$SPOOL_DIR"

TMP_DIR="$(mktemp -d "$TMP_PARENT/install.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT
export TMPDIR="$TMP_DIR"

TOTAL_STEPS=4
if [[ "$DIARIZE" -eq 1 ]]; then
  TOTAL_STEPS=5
fi
STEP=1

echo ""
echo "[${STEP}/${TOTAL_STEPS}] Checking CrispASR ($CRISPASR_VER for ${ARCH_NAME})..."
if command -v crispasr >/dev/null 2>&1; then
  echo "  CrispASR is already available in PATH: $(command -v crispasr)"
elif [[ -x "$BIN_DIR/crispasr" ]]; then
  echo "  CrispASR is already installed at $BIN_DIR/crispasr"
else
  CRISPASR_TGZ="$TMP_DIR/$CRISPASR_ARCHIVE"
  echo "  Downloading $CRISPASR_ARCHIVE ($CRISPASR_VER)..."
  download_verified "$CRISPASR_URL" "$CRISPASR_TGZ" "$CRISPASR_SHA256"
  echo "  SHA-256 verified OK."

  EXTRACT_DIR="$TMP_DIR/crispasr-extract"
  mkdir -p "$EXTRACT_DIR"
  tar -xzf "$CRISPASR_TGZ" -C "$EXTRACT_DIR" --no-same-owner

  EXTRACTED_ROOT="$EXTRACT_DIR/$CRISPASR_ARCHIVE_DIR"
  if [[ ! -x "$EXTRACTED_ROOT/crispasr" ]]; then
    echo "Error: archive does not contain the expected binary '${CRISPASR_ARCHIVE_DIR}/crispasr'." >&2
    exit 1
  fi

  TARGET_CRISPASR_DIR="$OPT_DIR/$CRISPASR_VER"
  rm -rf "$TARGET_CRISPASR_DIR"
  mv "$EXTRACTED_ROOT" "$TARGET_CRISPASR_DIR"
  ln -sfn "$TARGET_CRISPASR_DIR/crispasr" "$BIN_DIR/crispasr"
  if ! "$BIN_DIR/crispasr" --version >/dev/null 2>&1; then
    if [[ "$CRISPASR_NEEDS_VULKAN" -eq 1 ]]; then
      echo "Warning: '$BIN_DIR/crispasr' could not load its shared libraries (ensure 'libvulkan.so.1' / 'vulkan-loader' is installed)." >&2
    else
      echo "Warning: '$BIN_DIR/crispasr' could not run '--version' (verify system shared libraries)." >&2
    fi
  fi
  echo "  CrispASR installed at $BIN_DIR/crispasr"
fi

STEP=$((STEP + 1))
echo "[${STEP}/${TOTAL_STEPS}] Checking Cohere Transcribe 2 model (profile: $PROFILE)..."
if [[ "$PROFILE" == "desktop" ]]; then
  install_model_verified "$MODEL_DESKTOP_FILE" "$MODEL_DESKTOP_URL" "$MODEL_DESKTOP_SHA256"
else
  install_model_verified "$MODEL_LAPTOP_FILE" "$MODEL_LAPTOP_URL" "$MODEL_LAPTOP_SHA256"
fi

if [[ "$DIARIZE" -eq 1 ]]; then
  STEP=$((STEP + 1))
  echo "[${STEP}/${TOTAL_STEPS}] Checking Sortformer diarization model (Nemotron-3-Diarization)..."
  install_model_verified "$DIARIZE_MODEL_FILE" "$DIARIZE_MODEL_URL" "$DIARIZE_MODEL_SHA256"
fi

STEP=$((STEP + 1))
echo "[${STEP}/${TOTAL_STEPS}] Building and installing 'acta' binary..."
if command -v go >/dev/null 2>&1; then
  (cd "$SCRIPT_DIR" && CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$TMP_DIR/acta" ./cmd/acta)
  chmod 0755 "$TMP_DIR/acta"
  mv -f "$TMP_DIR/acta" "$BIN_DIR/acta"
else
  echo "  Using existing binary at $BIN_DIR/acta."
fi

if [[ -f "$CONFIG_FILE" ]]; then
  echo "  Keeping existing configuration at $CONFIG_FILE."
else
  INIT_ARGS=(init --profile "$PROFILE" --lang "$LANG_CODE")
  if [[ "$DIARIZE" -eq 1 ]]; then
    INIT_ARGS+=(--diarize)
  fi
  if [[ "$ARCHIVE_MONO" -eq 0 ]]; then
    INIT_ARGS+=(--archive-mono=false)
  fi
  if [[ -n "$EXTRA_APPS" ]]; then
    INIT_ARGS+=(--extra-apps "$EXTRA_APPS")
  fi
  if [[ -n "$DEFAULT_GPU_BACKEND" ]]; then
    INIT_ARGS+=(--gpu-backend "$DEFAULT_GPU_BACKEND")
  fi
  "$BIN_DIR/acta" "${INIT_ARGS[@]}"
fi

STEP=$((STEP + 1))
echo "[${STEP}/${TOTAL_STEPS}] Service configuration..."
if [[ "$ENABLE_SYSTEMD" -eq 1 && "$HAS_SYSTEMCTL" -eq 1 ]]; then
  mkdir -p "$SYSTEMD_DIR"
  install -m 0644 "$SCRIPT_DIR/deploy/acta.service" "$SYSTEMD_DIR/acta.service"
  if systemctl --user show-environment >/dev/null 2>&1; then
    systemctl --user daemon-reload
    systemctl --user enable acta.service
    systemctl --user restart acta.service
    echo "  systemd --user service enabled and started."
  else
    echo "  Warning: no active 'systemd --user' session bus detected (container or headless SSH)."
    echo "  Unit file installed at $SYSTEMD_DIR/acta.service."
    echo "  From your graphical desktop session, run:"
    echo "    systemctl --user daemon-reload && systemctl --user enable --now acta.service"
  fi
elif [[ "$HAS_SYSTEMCTL" -eq 0 ]]; then
  echo "  No 'systemctl' detected (non-systemd Linux distribution)."
  echo "  Start the daemon manually or from your desktop autostart / service supervisor:"
  echo "    $BIN_DIR/acta daemon"
else
  echo "  Skipped systemd --user setup (--no-systemd or declined in wizard)."
  echo "  Run '$BIN_DIR/acta daemon' manually whenever you want automatic call capture."
fi

echo ""
echo "Installation complete (everything installed strictly inside \$HOME, no root required)."
if [[ ":$PATH:" != *":$BIN_DIR:"* ]]; then
  echo "Note: '$BIN_DIR' is not in your current PATH. Add this to your shell profile:"
  echo "  export PATH=\"\$HOME/.local/bin:\$PATH\""
fi
echo "Run 'acta doctor' to verify your setup."
