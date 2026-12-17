# acta

[English](README.md) | **Español**

> ***Acta, non verba*** — *Hechos, no palabras.*

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3%2B-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

**`acta`** es un binario único y ligero escrito en Go (sin dependencias externas) para Linux con **PipeWire** que convierte llamadas de videoconferencia (navegador, Teams, Google Meet, Zoom, Slack) en transcripciones y actas de acuerdos en Markdown **100% locales y privadas**, sin bots invasivos y sin enviar audio ni texto a la nube.

> [!IMPORTANT]
> **Aviso de grabación automática y consentimiento:** `acta` funciona como un demonio en segundo plano que graba llamadas de audio automáticamente. **Cada usuario es exclusivamente responsable** de informar a los participantes y cumplir las leyes aplicables de privacidad y consentimiento de grabación (incluidas jurisdicciones de consentimiento de todas las partes) y las políticas de su entorno antes de grabar cualquier conversación. Las notificaciones de escritorio están **activadas por defecto** (`notifications_enabled: true`) para avisarte siempre que inicie una grabación; usa `acta pause [duración]` para pausar la captura automática en cualquier momento.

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
- **Procesamiento post-sesión en cola secuencial:** durante la llamada apenas consume ~15 MB de RAM; al finalizar transcribe offline con **Cohere Transcribe 2 / Nano** (mediante `CrispASR`) para generar `transcript.md` (o `transcripcion.md` con `--lang es`) completo y con marcas de tiempo. Opcionalmente (**beta**), si tienes un servidor LLM local compatible con OpenAI (**Ollama**, **vLLM** o `llama-server`), también genera `README.md` y `minutes.md` (`acuerdos.md`).
- **Soporte bilingüe (inglés principal, español secundario):** predeterminado en inglés, con perfil integrado en español (`--lang es`) para ASR, etiquetas de hablantes, prompts de resumen y archivos Markdown.

---

## Requisitos del sistema (Linux)

- **PipeWire** (`pw-dump`, `pipewire-pulse` / `pactl`, opcionalmente `wpctl`)
- **FFmpeg** (`ffmpeg` y `ffprobe` con soporte `libopus` y `pulse`)
- **Notificaciones de escritorio** (`notify-send`, recomendado; activado por defecto para avisar al iniciar cualquier grabación automática)
- **Motor ASR local:** [CrispASR](https://github.com/CrispStrobe/CrispASR) (librería de sistema `libvulkan.so.1` / `vulkan-loader`) + pesos GGUF de [Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) o [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano)
- **LLM local (opcional, beta — para minutas automáticas):** [Ollama](https://ollama.com/), [vLLM](https://github.com/vllm-project/vllm) o cualquier servidor local `/v1/chat/completions`. Si no hay LLM activo al colgar, `acta` guarda la transcripción íntegra en Markdown (lista para usarla en el chat/LLM que prefieras o resumirla después con `acta summarize`).

---

## Instalación rápida

### Script automatizado (`Linux x86_64`, sin permisos root)

`deploy/install.sh` instala exclusivamente dentro de `$HOME`, fija versiones y revisiones exactas y verifica checksums SHA-256 en todas las descargas (sin `curl | sh` ni `sudo`):

```bash
chmod +x deploy/install.sh

# Perfil ligero para laptops en español (Cohere Transcribe 2 Nano 450M + Ollama local)
./deploy/install.sh --profile laptop --lang es

# Perfil para equipos con GPU discreta en español (Cohere Transcribe 2 2B + Vulkan)
./deploy/install.sh --profile desktop --lang es

# Por defecto (sin --lang) configura inglés (--lang en)
./deploy/install.sh --profile laptop
```

### Compilación manual (Go 1.24+)

```bash
CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o ~/.local/bin/acta ./cmd/acta
acta init --profile desktop --lang es   # o --profile laptop [--lang en|es]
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
| `acta init [--profile desktop\|laptop] [--lang en\|es] [--force]` | Crea `~/.config/acta/config.json`. |
| `acta doctor` | Valida PipeWire, FFmpeg, CrispASR, modelo GGUF y endpoints LLM. |
| `acta daemon` | Inicia el demonio automático (gestionado por `systemd --user`). |
| `acta status` | Muestra estado actual, niveles dBFS de Mic/Remoto y cola de trabajo. |
| `acta pause [duración]` | Pausa temporalmente la grabación automática (ej. `acta pause 30m`). |
| `acta resume` | Reanuda la vigilancia automática. |
| `acta stop` | Detiene manualmente la grabación actual y la procesa de inmediato. |
| `acta import <archivo> [--stereo-split] [--name tema]` | Transcribe y resume un archivo existente (`.mp4`, `.opus`, `.wav`, `.mp3`). |
| `acta summarize <carpeta>` | Genera o regenera `README.md` y el acta en una carpeta existente. |
| `acta version` | Muestra versión y licencia. |

---

## Configuración personal

La configuración reside fuera del repositorio en `~/.config/acta/config.json`. Ahí puedes ajustar:

- `asr_language` y `summary_language`: códigos de idioma ISO-639-1 (`"en"` por defecto; `"es"` activa transcripción, prompts y actas en español).
- `speaker_self` y `speaker_remote`: etiquetas de hablantes para canales Izquierdo/Derecho (`"Yo"` / `"Interlocutores"` con `--lang es`).
- `notifications_enabled`: `true` por defecto — muestra notificaciones de escritorio al iniciar/finalizar una grabación automática o ante pérdida de señal.
- `keep_audio`: `true` conserva el `.opus` comprimido en `audio/`; `false` lo elimina tras guardar los Markdown.
- `output_dir`: directorio destino (por defecto `$XDG_DOCUMENTS_DIR/acta`).
- `llm_endpoints`: lista ordenada de servidores OpenAI-compatibles (locales o en tu propia red LAN privada).

---

## Historial de cambios y versionado

`acta` sigue [Versionado Semántico (SemVer)](https://semver.org/lang/es/) y [Keep a Changelog](CHANGELOG.md). Mientras permanezca en versiones `0.x`, los comandos y el esquema de configuración pueden cambiar antes de `1.0.0`.

---

## Consentimiento de grabación y uso responsable

`acta` es una herramienta personal de productividad y privacidad local que graba llamadas de audio automáticamente al ejecutarse como demonio.

- **Consentimiento y cumplimiento legal:** cada usuario es exclusivamente responsable de avisar a los participantes y obtener el consentimiento exigido por las leyes locales/nacionales de privacidad y grabación de audio (incluidas jurisdicciones de consentimiento bilateral o de todas las partes), así como de cumplir las políticas de su empresa o entorno.
- **Notificación de grabación por defecto:** de forma predeterminada (`notifications_enabled: true`), `acta` emite una notificación de escritorio al comenzar y terminar cada grabación automática para que la captura nunca ocurra sin tu conocimiento.
- **Pausa rápida:** ejecuta `acta pause` (o `acta pause 30m`) antes de llamadas sensibles o privadas para desactivar temporalmente la captura automática, o `acta stop` para detener de inmediato una grabación en curso.

---

## Licencia y componentes de terceros

Distribuido bajo la licencia **GNU General Public License v3.0 o posterior (`GPL-3.0-or-later`)**. Consulta [LICENSE](LICENSE) para el texto íntegro y literal de GNU GPL v3.0.

Este repositorio no redistribuye binarios ni pesos de modelos de terceros; el instalador y la ejecución utilizan componentes externos independientes bajo sus propias licencias:

| Componente externo | Licencia | Fuente |
|---|---|---|
| **CrispASR** | MIT | [CrispStrobe/CrispASR](https://github.com/CrispStrobe/CrispASR) |
| **Cohere Transcribe 2 / Nano** (modelos base) | Apache-2.0 | [CohereLabs/cohere-transcribe-2.0](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) / [cohere-transcribe-2.0-nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano) |
| **Cohere Transcribe 2 / Nano GGUF** (pesos cuantizados) | Apache-2.0 | [cstr/cohere-transcribe-2.0-GGUF](https://huggingface.co/cstr/cohere-transcribe-2.0-GGUF) / [cohere-transcribe-2.0-nano-GGUF](https://huggingface.co/cstr/cohere-transcribe-2.0-nano-GGUF) |
| **PipeWire** y **FFmpeg** | MIT / LGPL / GPL (invocados como subprocesos del sistema) | Paquetes del sistema Linux |

Copyright (C) 2026 Orlando Aguilar — `orlando.aguilar@ouarit.com`
