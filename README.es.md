# acta

[English](README.md) | **Español**

> ***Acta, non verba*** — *Hechos, no palabras.*

[![License: GPL v3](https://img.shields.io/badge/License-GPLv3%2B-blue.svg)](https://www.gnu.org/licenses/gpl-3.0)

> [!NOTE]
> **Estado beta (0.x):** Este es software pre-1.0; los flags del CLI, los nombres de archivos de salida y los campos de `~/.config/acta/config.json` pueden cambiar entre versiones menores.

**`acta`** es un binario único y ligero escrito en Go (sin dependencias externas) para Linux con **PipeWire** que convierte llamadas de videoconferencia (navegador, Teams, Google Meet, Zoom, Slack) en transcripciones y actas de acuerdos en Markdown **100% locales y privadas**, sin bots invasivos y sin enviar audio ni texto a la nube.

> [!IMPORTANT]
> **Aviso de grabación automática y consentimiento:** `acta` funciona como un demonio en segundo plano que graba llamadas de audio automáticamente. **Cada usuario es exclusivamente responsable** de informar a los participantes y cumplir las leyes aplicables de privacidad y consentimiento de grabación (incluidas jurisdicciones de consentimiento de todas las partes) y las políticas de su entorno antes de grabar cualquier conversación. Las notificaciones de escritorio están **activadas por defecto** (`notifications_enabled: true`) para avisarte siempre que inicie una grabación; usa `acta pause [duración]` para pausar la captura automática en cualquier momento.

---

## Características principales

- **Detección 100% automática en PipeWire:** observa eventos del grafo de audio (`pw-dump -m`) y comienza a grabar cuando una aplicación permitida activa micrófono + audio (ignorando reproducción pasiva de música o video — consulta [Limitaciones conocidas](#limitaciones-conocidas) para la salvedad del micrófono abierto).
- **Solo audio con separación de canales y diarización local opcional:** graba en `.opus` estéreo compacto (**Izquierdo** = tu micrófono, **Derecho** = audio remoto de la llamada) para atribución clara y telemetría por canal. Opcionalmente (`asr_diarize: true`), separa a los participantes remotos con etiquetas anónimas por sesión (`Yo / Hablante 1 / Hablante 2` o `Me / Speaker 1 / Speaker 2`) usando Sortformer GGUF nativo o `--diarize-speakers` — sin biometría persistente ni bases de huellas de voz.
- **Archivo de audio cómodo para audífonos:** mantiene la captura y transcripción interna en estéreo L/R, y al archivar mezcla `audio/grabacion.opus` a mono centrado (`archive_audio_mono: true` por defecto) para escucharlo de forma natural en ambos oídos.
- **Resiliencia ante cortes, apagones y falsos positivos:**
  - *Debounce* de inicio (`5s`) para filtrar comprobaciones breves de permisos.
  - Ventana de gracia de reconexión (`45s`) para mantener una sola sesión si recargas la pestaña.
  - Descarte automático de sesiones cortas (`<60s`).
  - Re-enlace automático al cambiar de audífonos Bluetooth o USB en medio de una llamada.
  - Spool persistente resistente a apagones (`~/.local/share/acta/spool`) con recuperación automática de segmentos huérfanos al iniciar el demonio.
- **Monitor de señal en tiempo real:** calcula niveles RMS/dBFS por canal y emite alertas de escritorio ante micrófono muteado/cero digital, ausencia inicial de audio remoto, asimetría prolongada o inactividad total (auto-cierre).
- **Procesamiento post-sesión en cola secuencial:** bajo consumo mientras graba (medido en ~60–80 MB RSS para `acta` + `ffmpeg` en pruebas reales con PipeWire); al finalizar transcribe offline con **Cohere Transcribe 2 / Nano** (mediante `CrispASR`; el modelo se carga en un proceso separado, medido en ~590 MB RSS para Nano y ~1.7 GB para q6) para generar `transcript.md` (o `transcripcion.md` con `--lang es`) completo y con marcas de tiempo. Opcionalmente (**beta**), si tienes un servidor LLM local compatible con OpenAI (**Ollama**, **vLLM** o `llama-server`), genera `README.md` y `minutes.md` (`acuerdos.md`) — usando resumen por bloques (*map-reduce*) en llamadas largas para no omitir contenido intermedio. Si ningún LLM responde, la carpeta queda limpia sin archivos de actas vacíos y puedes ejecutar `acta summarize <carpeta>` después.
- **Soporte bilingüe y detección automática de idioma:** predeterminado en inglés, con perfil en español (`--lang es`) y detección automática por sesión (`--lang auto` / `asr_language: "auto"` + `summary_language: "auto"`).

---

## Requisitos del sistema (Linux)

### Entornos probados

- **Fedora Linux 45** (KDE Plasma, `x86_64`, PipeWire, systemd)
- **CachyOS** (KDE Plasma, `x86_64`, PipeWire, systemd)

**Experimental / sin probar:** Linux `aarch64` y sistemas sin `systemd` (Void, Gentoo OpenRC, Artix, etc.). Otros entornos de escritorio y configuraciones de audio aún no se han validado; los reportes son bienvenidos.

### Dependencias

- **PipeWire** (`pw-dump`, `pipewire-pulse` / `pactl`, opcionalmente `wpctl`)
- **FFmpeg** (`ffmpeg` y `ffprobe` con soporte `libopus` y `pulse`)
- **Go 1.24+** (requisito de compilación: `deploy/install.sh` compila `acta` si `go` está disponible; si no, reutiliza un binario existente en `~/.local/bin/acta`; en Fedora instálalo con `sudo dnf install golang`)
- **Notificaciones de escritorio** (`notify-send`, recomendado; activado por defecto para avisar al iniciar cualquier grabación automática)
- **Motor ASR local:** [CrispASR](https://github.com/CrispStrobe/CrispASR) (librería de sistema `libvulkan.so.1` / `vulkan-loader`) + pesos GGUF de [Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0) o [Cohere Transcribe 2 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano)
- **LLM local (opcional, beta — para minutas automáticas):** [Ollama](https://ollama.com/), [vLLM](https://github.com/vllm-project/vllm) o cualquier servidor local `/v1/chat/completions`. Si no hay LLM activo al colgar, `acta` guarda la transcripción íntegra en Markdown (lista para usarla en el chat/LLM que prefieras o resumirla después con `acta summarize`).

---

## Instalación rápida

### Wizard interactivo e instalador automático (`Linux x86_64` probado; `aarch64` experimental, sin permisos root)

`deploy/install.sh` instala exclusivamente dentro de `$HOME`, fija versiones y revisiones exactas, verifica checksums SHA-256 en todas las descargas (sin `curl | sh` ni `sudo`), y está orientado a Linux `x86_64` con PipeWire y `systemd --user`. Linux `aarch64` y distros sin `systemd` (Void, Gentoo OpenRC, Artix, etc.) son **experimentales y no han sido probadas**. Compilar el binario `acta` con el instalador requiere **Go 1.24+** en `PATH` (en Fedora: `sudo dnf install golang`; si no hay `go`, reutiliza un binario existente en `~/.local/bin/acta`):

```bash
chmod +x deploy/install.sh

# Wizard interactivo en bash puro (detecta hardware, distro/paquetes, RAM, GPU Vulkan e idioma)
./deploy/install.sh

# Instalación no interactiva (--auto también se activa automáticamente si stdin no es TTY)
./deploy/install.sh --auto --profile laptop --lang es
./deploy/install.sh --auto --profile desktop --lang es --diarize
./deploy/install.sh --auto --profile laptop --lang auto --extra-apps discord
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
systemctl --user status acta.service        # consulta el estado del servicio
journalctl --user -u acta.service -f       # sigue los logs del demonio
```

Controles útiles: `systemctl --user restart acta.service` tras recompilar o cambiar la configuración, y `journalctl --user -u acta.service -n 100` para revisar los logs recientes.

### Pruebas (unidad vs. contratos externos en vivo)

La suite predeterminada es hermética y rápida (fakes/fixtures para lógica, FSM, propiedades, fuzzing y condiciones de carrera):

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go test -race ./...
```

Para detectar cambios de contrato en las herramientas externas instáladas, ejecuta la suite de integración en vivo:

```bash
go test -tags=integration ./...
```

Prueba PipeWire real (`pw-dump`, `pw-dump -m`, `pactl`, `paplay`, `parec`), FFmpeg real con los argumentos de grabación de producción, `notify-send` real y flags/JSON reales de CrispASR. Define `ACTA_LIVE_AUDIO=/ruta/a/voz.opus` para ejecutar también el pipeline completo FFmpeg + CrispASR (la muestra se copia a un directorio temporal y nunca se modifica). Variables opcionales: `ACTA_ASR_BINARY` y `ACTA_ASR_MODEL`; las pruebas se omiten con un motivo explícito si falta una sesión o un recurso local.

---

## Comandos

| Comando | Descripción |
|---|---|
| `acta init [--profile desktop\|laptop] [--lang en\|es\|auto] [--diarize] [--force]` | Crea `~/.config/acta/config.json` (también acepta `--archive-mono=false`, `--extra-apps`, `--gpu-backend`). |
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

## Limitaciones conocidas

- **Un navegador con un stream de micrófono abierto puede detectarse como llamada.** La detección exige una entrada y una salida de audio activas de la misma app incluida en `allowed_apps`. Si un navegador mantiene un stream de micrófono abierto (por ejemplo, una pestaña con permiso de micrófono que quedó activa) mientras reproduce un video, no se distingue de una llamada WebRTC y se inicia una grabación. Solución temporal: cierra la pestaña que usa el micrófono, ejecuta `acta pause` o quita la app de `allowed_apps`. Corrección prevista: exigir actividad de audio real en el stream de entrada antes de grabar.

---

## Cómo reportar errores

Abre un issue en [github.com/ouarIT/acta/issues](https://github.com/ouarIT/acta/issues).

Para ayudar a diagnosticar, incluye:

- La salida de `acta doctor`.
- Logs recientes del demonio: `journalctl --user -u acta.service -n 200 --no-pager`.
- `acta version`, tu distribución de Linux y entorno de escritorio, y versiones de PipeWire, FFmpeg y CrispASR.
- Pasos claros para reproducirlo (qué app estaba en `allowed_apps`, si el audio estaba muteado, etc.).

**No adjuntes grabaciones de audio, transcripciones, nombres de participantes ni otros datos personales sensibles.** Borra nombres de usuario y rutas personales de `acta doctor` y de los logs antes de publicarlos.

---

## Configuración personal

La configuración reside fuera del repositorio en `~/.config/acta/config.json`. Ahí puedes ajustar:

- `asr_language` y `summary_language`: códigos de idioma ISO-639-1 (`"en"` por defecto, `"es"` español) o `"auto"` para detección automática de idioma por sesión mediante CrispASR (`probe`).
- `asr_diarize` y `asr_diarize_model_path`: activa la diarización local opcional de hablantes (`false` por defecto). Usa NVIDIA Nemotron-3-Diarization (Sortformer GGUF) cuando `asr_diarize_model_path` está definido, o `--diarize-speakers` anónimo por sesión si está vacío — nunca biometría persistente.
- `speaker_self` y `speaker_remote`: etiquetas de hablantes para canales Izquierdo/Derecho (`"Yo"` / `"Interlocutores"` con `--lang es`).
- `notifications_enabled`: `true` por defecto — muestra notificaciones de escritorio al iniciar/finalizar una grabación automática o ante pérdida de señal.
- `keep_audio` y `archive_audio_mono`: `keep_audio: true` conserva el `.opus` en `audio/`; `archive_audio_mono: true` (por defecto) mezcla el audio archivado a mono centrado tras transcribir en estéreo L/R (`false` conserva el estéreo L/R original).
- `output_dir`: directorio destino (por defecto `$XDG_DOCUMENTS_DIR/acta`). Las grabaciones activas se escriben en el spool persistente `${XDG_DATA_HOME:-~/.local/share}/acta/spool`.
- `llm_endpoints` y `llm_max_chars`: lista ordenada de servidores OpenAI-compatibles (locales o en LAN privada); si la transcripción supera `llm_max_chars`, se resume por bloques (*map-reduce*).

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
| **NVIDIA Nemotron-3-Diarization GGUF** (diarización Sortformer opcional) | OpenMDW-1.1 | [nvidia/Nemotron-3-Diarization](https://huggingface.co/nvidia/Nemotron-3-Diarization) |
| **PipeWire** y **FFmpeg** | MIT / LGPL / GPL (invocados como subprocesos del sistema) | Paquetes del sistema Linux |

Metadatos de licencia verificados en las tarjetas de modelo de Hugging Face (Cohere Transcribe 2 / Nano y repositorios GGUF de `cstr`: Apache-2.0; NVIDIA Nemotron-3-Diarization: OpenMDW-1.1) y en el archivo LICENSE del repositorio de CrispASR (MIT) el 2026-12-16.

Copyright (C) 2026 Orlando Aguilar
