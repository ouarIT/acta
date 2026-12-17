#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

set -euo pipefail

# Instalador genérico de 'acta' para Linux (x86_64) con PipeWire + systemd --user.
# Uso: ./deploy/install.sh [--profile desktop|laptop]

PROFILE="laptop"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile)
      PROFILE="${2:-}"
      shift 2
      ;;
    --profile=*)
      PROFILE="${1#*=}"
      shift
      ;;
    -h|--help)
      echo "Uso: $0 [--profile desktop|laptop]"
      exit 0
      ;;
    *)
      echo "Opción desconocida: $1" >&2
      exit 1
      ;;
  esac
done

if [[ "$PROFILE" != "desktop" && "$PROFILE" != "laptop" ]]; then
  echo "Perfil inválido: '$PROFILE' (usa 'desktop' o 'laptop')" >&2
  exit 1
fi

CRISPASR_VER="v0.8.60"
OPT_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/acta/crispasr"
BIN_DIR="$HOME/.local/bin"
MODELS_DIR="${XDG_DATA_HOME:-$HOME/.local/share}/acta/models"
SYSTEMD_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

mkdir -p "$OPT_DIR" "$BIN_DIR" "$MODELS_DIR" "$SYSTEMD_DIR"

echo "[1/4] Verificando CrispASR ($CRISPASR_VER Vulkan/CPU)..."
if ! command -v crispasr >/dev/null 2>&1 && [[ ! -x "$BIN_DIR/crispasr" ]]; then
  curl -L --fail -o "$TMP_DIR/crispasr-vulkan.tar.gz" \
    "https://github.com/CrispStrobe/CrispASR/releases/download/${CRISPASR_VER}/crispasr-linux-x86_64-vulkan.tar.gz"
  tar -xzf "$TMP_DIR/crispasr-vulkan.tar.gz" -C "$OPT_DIR"
  ln -sf "$OPT_DIR/crispasr-linux-x86_64-vulkan/crispasr" "$BIN_DIR/crispasr"
fi

echo "[2/4] Verificando modelo Cohere Transcribe 2 (perfil: $PROFILE)..."
if [[ "$PROFILE" == "desktop" ]]; then
  MODEL_FILE="cohere-transcribe-2-q6_k.gguf"
  MODEL_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF/resolve/main/${MODEL_FILE}"
else
  MODEL_FILE="cohere-transcribe-2-nano-q8_0.gguf"
  MODEL_URL="https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF/resolve/main/${MODEL_FILE}"
fi

if [[ ! -f "$MODELS_DIR/$MODEL_FILE" ]]; then
  curl -L --fail -o "$MODELS_DIR/$MODEL_FILE" "$MODEL_URL"
fi

echo "[3/4] Compilando e instalando binario 'acta'..."
if command -v go >/dev/null 2>&1; then
  (cd "$SCRIPT_DIR" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$BIN_DIR/acta" ./cmd/acta)
elif [[ -x "$BIN_DIR/acta" ]]; then
  echo "  Usando binario existente en $BIN_DIR/acta."
else
  echo "No se encontró 'go' en PATH ni binario previo en $BIN_DIR/acta." >&2
  exit 1
fi
chmod +x "$BIN_DIR/acta"

"$BIN_DIR/acta" init --profile "$PROFILE" || true

echo "[4/4] Habilitando servicio systemd --user..."
cp "$SCRIPT_DIR/deploy/acta.service" "$SYSTEMD_DIR/acta.service"
systemctl --user daemon-reload
systemctl --user enable --now acta.service

echo ""
echo "Instalación completa. Ejecuta 'acta doctor' para verificar el estado."
