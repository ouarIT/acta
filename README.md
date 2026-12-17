# acta

> ***Acta, non verba*** — *Hechos, no palabras.*

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3%2B-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

**`acta`** es un binario único y ligero escrito en Go (sin dependencias externas) para Linux con **PipeWire** que convierte llamadas de videoconferencia (navegador, Teams, Google Meet, Zoom, Slack) en transcripciones y actas de acuerdos en Markdown **100% locales y privadas**, sin bots invasivos y sin enviar audio ni texto a la nube.

---

## Características principales

- **Detección 100% automática en PipeWire:** observa eventos del grafo de audio (`pw-dump -m`) y comienza a grabar cuando una aplicación permitida activa micrófono + audio (ignorando reproducción pasiva de música o video).
- **Solo audio con separación de canales:** graba en `.opus` estéreo compacto (**Izquierdo** = tu micrófono, **Derecho** = audio remoto de la llamada), obteniendo atribución clara entre tus intervenciones y las de tus interlocutores sin capturar pantalla ni requerir diarización pesada.
- **Resiliencia ante cortes y falsos positivos:**
  - *Debounce* de inicio (`5s`) para filtrar comprobaciones breves de permisos.
  - Ventana de gracia de reconexión (`45s`) para mantener una sola sesión si recargas la pestaña.
  - Descarte automático de sesiones cortas (`<60s`).
  - Re-enlace automático al cambiar de audífonos Bluetooth o USB en medio de una llamada.
- **Monitor de señal en tiempo real:** calcula niveles RMS/dBFS por canal y emite alertas de escritorio ante micrófono muteado/cero digital, ausencia inicial de audio remoto, asimetría prolongada o inactividad total (auto-cierre).
- **Procesamiento post-sesión en cola secuencial:** durante la llamada apenas consume ~15 MB de RAM; al finalizar transcribe offline con **Cohere Transcribe 2 / Nano** (mediante `CrispASR`) y genera `README.md`, `acuerdos.md` y `transcripcion.md` usando cualquier servidor LLM local compatible con OpenAI (**Ollama**, **vLLM** o `llama-server`).

---

## Requisitos del sistema (Linux)

- **PipeWire** (`pw-dump`, `pipewire-pulse` / `pactl`, opcionalmente `wpctl`)
- **FFmpeg** (`ffmpeg` y `ffprobe` con soporte `libopus` y `pulse`)
- **Notificaciones de escritorio** (`notify-send`, opcional)
- **Motor ASR local:** [CrispASR](https://github.com/CrispStrobe/CrispASR) + pesos GGUF de [Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) o [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano)
- **LLM local (opcional para minutas):** [Ollama](https://ollama.com/), [vLLM](https://github.com/vllm-project/vllm) o cualquier servidor local `/v1/chat/completions`. Si no hay LLM activo al colgar, `acta` conserva la transcripción íntegra y permite resumirla después con `acta summarize`.

---

## Instalación rápida

### Script automatizado

```bash
chmod +x deploy/install.sh

# Perfil ligero para laptops (Cohere Transcribe 2 Nano 450M + Ollama local)
./deploy/install.sh --profile laptop

# Perfil para equipos con GPU discreta (Cohere Transcribe 2 2B + Vulkan)
./deploy/install.sh --profile desktop
```

### Compilación manual (Go 1.24+)

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/acta ./cmd/acta
acta init --profile desktop   # o --profile laptop
acta doctor
```

Para habilitar el servicio automático de usuario:

```bash
mkdir -p ~/.config/systemd/user
cp deploy/acta.service ~/.config/systemd/user/acta.service
systemctl --user daemon-reload
systemctl --user enable --now acta.service
```

---

## Comandos

| Comando | Descripción |
|---|---|
| `acta init [--profile desktop\|laptop]` | Crea `~/.config/acta/config.json`. |
| `acta doctor` | Valida PipeWire, FFmpeg, CrispASR, modelo GGUF y endpoints LLM. |
| `acta daemon` | Inicia el demonio automático (gestionado por `systemd --user`). |
| `acta status` | Muestra estado actual, niveles dBFS de Mic/Remoto y cola de trabajo. |
| `acta pause [duración]` | Pausa temporalmente la grabación automática (ej. `acta pause 30m`). |
| `acta resume` | Reanuda la vigilancia automática. |
| `acta stop` | Detiene manualmente la grabación actual y la procesa de inmediato. |
| `acta import <archivo> [--stereo-split] [--name tema]` | Transcribe y resume un archivo existente (`.mp4`, `.opus`, `.wav`, `.mp3`). |
| `acta summarize <carpeta>` | Genera o regenera `README.md` y `acuerdos.md` en una carpeta existente. |

---

## Configuración personal

La configuración reside fuera del repositorio en `~/.config/acta/config.json`. Ahí puedes ajustar:

- `speaker_self` y `speaker_remote`: etiquetas de hablantes para canales Izquierdo/Derecho.
- `keep_audio`: `true` conserva el `.opus` comprimido en `audio/`; `false` lo elimina tras guardar los Markdown.
- `output_dir`: directorio destino (por defecto `$XDG_DOCUMENTS_DIR/acta`).
- `llm_endpoints`: lista ordenada de servidores OpenAI-compatibles (locales o en tu propia red LAN privada).

---

## Aviso de uso responsable

`acta` es una herramienta personal de productividad y privacidad local. Cada usuario es exclusivamente responsable de cumplir las leyes aplicables sobre privacidad, consentimiento de grabación de audio y políticas de su entorno antes de grabar conversaciones.

---

## Licencia y componentes de terceros

Distribuido bajo la licencia **GNU General Public License v3.0 o posterior (`GPL-3.0-or-later`)**. Consulta [LICENSE](LICENSE) para el texto íntegro.

Este repositorio no redistribuye binarios ni pesos de modelos de terceros; el instalador y la ejecución utilizan herramientas independientes bajo sus propias licencias:

| Componente externo | Licencia | Fuente |
|---|---|---|
| **CrispASR** | MIT | [CrispStrobe/CrispASR](https://github.com/CrispStrobe/CrispASR) |
| **Cohere Transcribe 2 / Nano** | Apache-2.0 | [CohereLabs](https://huggingface.co/CohereLabs) / GGUF por [cstr](https://huggingface.co/cstr) |
| **PipeWire** y **FFmpeg** | MIT / LGPL / GPL (invocados como subprocesos del sistema) | Paquetes del sistema Linux |

Copyright (C) 2026 Orlando Aguilar — `orlando.aguilar@ouarit.com`
