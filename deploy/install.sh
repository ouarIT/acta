#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

set -euo pipefail

# Generic installer for 'acta' on Linux (x86_64) with PipeWire + systemd --user.
# Installs strictly inside $HOME, without root privileges or 'curl | sh',
# pinning exact releases/revisions and verifying SHA-256 checksums on all downloads.
# Usage: ./deploy/install.sh [--profile desktop|laptop] [--lang en|es]

PROFILE="laptop"
LANG_CODE="en"
while [[ $# -gt 0 ]]; do
  case "$1" in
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
        echo "Error: --lang requires a value ('en' or 'es')." >&2
        exit 1
      fi
      LANG_CODE="$2"
      shift 2
      ;;
    --lang=*)
      LANG_CODE="${1#*=}"
      shift
      ;;
    -h|--help)
      echo "Usage: $0 [--profile desktop|laptop] [--lang en|es]"
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 1
      ;;
  esac
done

if [[ "$PROFILE" != "desktop" && "$PROFILE" != "laptop" ]]; then
  echo "Invalid profile: '$PROFILE' (use 'desktop' or 'laptop')." >&2
  exit 1
fi

if [[ "$LANG_CODE" != "en" && "$LANG_CODE" != "es" ]]; then
  echo "Invalid language: '$LANG_CODE' (use 'en' or 'es')." >&2
  exit 1
fi

if [[ "${EUID:-$(id -u)}" -eq 0 ]]; then
  echo "Error: do not run this installer as root or with sudo." >&2
  echo "       'acta' installs exclusively inside \$HOME as a user service (systemd --user)." >&2
  exit 1
fi

OS_NAME="$(uname -s)"
ARCH_NAME="$(uname -m)"
if [[ "$OS_NAME" != "Linux" || "$ARCH_NAME" != "x86_64" ]]; then
  echo "Error: this installer only supports Linux x86_64 (detected: ${OS_NAME}/${ARCH_NAME})." >&2
  exit 1
fi

if [[ -z "${HOME:-}" || ! -d "$HOME" ]]; then
  echo "Error: HOME is not set or is not a valid directory." >&2
  exit 1
fi

require_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Error: required tool '$1' was not found in PATH." >&2
    exit 1
  fi
}

for cmd in curl tar sha256sum mktemp realpath install systemctl; do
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
CRISPASR_ARCHIVE="crispasr-linux-x86_64-vulkan.tar.gz"
CRISPASR_URL="https://github.com/CrispStrobe/CrispASR/releases/download/${CRISPASR_VER}/${CRISPASR_ARCHIVE}"
CRISPASR_SHA256="eb41ae6b455bce01e4e238260b29c3697b9e0c0e65af4b2e97856cc17abb8ab5"

MODEL_DESKTOP_FILE="cohere-transcribe-2-q6_k.gguf"
MODEL_DESKTOP_REV="22225efed010d41d55c7b6e188111088fab07be4"
MODEL_DESKTOP_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF/resolve/${MODEL_DESKTOP_REV}/${MODEL_DESKTOP_FILE}"
MODEL_DESKTOP_SHA256="ec82474c15aaa0b071b58fdb94fb989224fd4d44b1916dbcd0038b8d11a35fc9"

MODEL_LAPTOP_FILE="cohere-transcribe-2-nano-q8_0.gguf"
MODEL_LAPTOP_REV="e6ea048e799a67d0d41085ccb48d72f34a6aaecb"
MODEL_LAPTOP_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF/resolve/${MODEL_LAPTOP_REV}/${MODEL_LAPTOP_FILE}"
MODEL_LAPTOP_SHA256="190d17c4cc5eb57cea55d4b8dae41ec1c033c6f7e8a7bd1efcd526d0cc4e9037"

DATA_HOME="${XDG_DATA_HOME:-$HOME/.local/share}"
CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
CACHE_HOME="${XDG_CACHE_HOME:-$HOME/.cache}"

OPT_DIR="$DATA_HOME/acta/crispasr"
BIN_DIR="$HOME/.local/bin"
MODELS_DIR="$DATA_HOME/acta/models"
CONFIG_FILE="$CONFIG_HOME/acta/config.json"
SYSTEMD_DIR="$CONFIG_HOME/systemd/user"
TMP_PARENT="$CACHE_HOME/acta"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

assert_inside_home "OPT_DIR" "$OPT_DIR"
assert_inside_home "BIN_DIR" "$BIN_DIR"
assert_inside_home "MODELS_DIR" "$MODELS_DIR"
assert_inside_home "CONFIG_FILE" "$CONFIG_FILE"
assert_inside_home "SYSTEMD_DIR" "$SYSTEMD_DIR"
assert_inside_home "TMP_PARENT" "$TMP_PARENT"

if ! command -v go >/dev/null 2>&1 && [[ ! -x "$BIN_DIR/acta" ]]; then
  echo "Error: 'go' was not found in PATH and no existing binary was found at $BIN_DIR/acta." >&2
  exit 1
fi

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

  curl --fail --show-error --location \
    --proto '=https' --proto-redir '=https' --tlsv1.2 \
    --retry 3 --retry-delay 2 \
    --progress-bar \
    -o "$dest" "$url"

  if ! verify_sha256 "$dest" "$expected_sha"; then
    rm -f "$dest"
    return 1
  fi
}

mkdir -p "$OPT_DIR" "$BIN_DIR" "$MODELS_DIR" "$SYSTEMD_DIR" "$TMP_PARENT"

TMP_DIR="$(mktemp -d "$TMP_PARENT/install.XXXXXX")"
trap 'rm -rf "$TMP_DIR"' EXIT
export TMPDIR="$TMP_DIR"

echo "[1/4] Checking CrispASR ($CRISPASR_VER Vulkan/CPU)..."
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

  EXTRACTED_ROOT="$EXTRACT_DIR/crispasr-linux-x86_64-vulkan"
  if [[ ! -x "$EXTRACTED_ROOT/crispasr" ]]; then
    echo "Error: archive does not contain the expected binary 'crispasr-linux-x86_64-vulkan/crispasr'." >&2
    exit 1
  fi

  TARGET_CRISPASR_DIR="$OPT_DIR/$CRISPASR_VER"
  rm -rf "$TARGET_CRISPASR_DIR"
  mv "$EXTRACTED_ROOT" "$TARGET_CRISPASR_DIR"
  ln -sfn "$TARGET_CRISPASR_DIR/crispasr" "$BIN_DIR/crispasr"
  if ! "$BIN_DIR/crispasr" --version >/dev/null 2>&1; then
    echo "Warning: '$BIN_DIR/crispasr' could not load its shared libraries (ensure 'libvulkan.so.1' / 'vulkan-loader' is installed)." >&2
  fi
  echo "  CrispASR installed at $BIN_DIR/crispasr"
fi

echo "[2/4] Checking Cohere Transcribe 2 model (profile: $PROFILE)..."
if [[ "$PROFILE" == "desktop" ]]; then
  MODEL_FILE="$MODEL_DESKTOP_FILE"
  MODEL_URL="$MODEL_DESKTOP_URL"
  MODEL_SHA256="$MODEL_DESKTOP_SHA256"
else
  MODEL_FILE="$MODEL_LAPTOP_FILE"
  MODEL_URL="$MODEL_LAPTOP_URL"
  MODEL_SHA256="$MODEL_LAPTOP_SHA256"
fi

MODEL_DEST="$MODELS_DIR/$MODEL_FILE"
if [[ -f "$MODEL_DEST" ]]; then
  echo "  Existing model found; verifying SHA-256 integrity..."
  if verify_sha256 "$MODEL_DEST" "$MODEL_SHA256"; then
    echo "  SHA-256 verified OK ($MODEL_DEST)."
  else
    echo "  The existing file may be incomplete or modified." >&2
    echo "  Remove it manually ('rm \"$MODEL_DEST\"') and re-run the installer." >&2
    exit 1
  fi
else
  MODEL_TMP="$TMP_DIR/$MODEL_FILE"
  echo "  Downloading $MODEL_FILE..."
  download_verified "$MODEL_URL" "$MODEL_TMP" "$MODEL_SHA256"
  mv -f "$MODEL_TMP" "$MODEL_DEST"
  echo "  SHA-256 verified OK -> $MODEL_DEST"
fi

echo "[3/4] Building and installing 'acta' binary..."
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
  "$BIN_DIR/acta" init --profile "$PROFILE" --lang "$LANG_CODE"
fi

echo "[4/4] Enabling systemd --user service..."
install -m 0644 "$SCRIPT_DIR/deploy/acta.service" "$SYSTEMD_DIR/acta.service"
if systemctl --user show-environment >/dev/null 2>&1; then
  systemctl --user daemon-reload
  systemctl --user enable acta.service
  systemctl --user restart acta.service
else
  echo "  Warning: no active 'systemd --user' session bus detected (container or headless SSH)."
  echo "  Unit file installed at $SYSTEMD_DIR/acta.service."
  echo "  From your graphical desktop session, run:"
  echo "    systemctl --user daemon-reload && systemctl --user enable --now acta.service"
fi

echo ""
echo "Installation complete (everything installed strictly inside \$HOME, no root required)."
if [[ ":$PATH:" != *":$BIN_DIR:"* ]]; then
  echo "Note: '$BIN_DIR' is not in your current PATH. Add this to your shell profile:"
  echo "  export PATH=\"\$HOME/.local/bin:\$PATH\""
fi
echo "Run 'acta doctor' to verify your setup."
