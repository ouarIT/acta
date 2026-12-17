# AGENTS.md — Guía de arquitectura y objetivos para `acta`

> ***Acta, non verba*** — *Hechos, no palabras.*

Este archivo define los objetivos, principios de diseño y reglas de contribución para agentes de código y colaboradores humanos que trabajen en **`acta`**.

---

## 1. Propósito del proyecto

**`acta`** es un proyecto personal e independiente de software libre (**GPL-3.0-or-later**) que provee un binario único y ligero en Go para sistemas Linux con **PipeWire**. Su objetivo es capturar exclusivamente audio de llamadas o reuniones, vigilar la salud de la señal en tiempo real y producir transcripciones y actas estructuradas en Markdown **100% en local**, sin bots invasivos y sin depender de servicios en la nube.

---

## 2. Objetivos técnicos

1. **Binario único y sin dependencias externas en Go:**
   - Utilizar exclusivamente la librería estándar de Go (`CGO_ENABLED=0`) para generar un ejecutable portable entre distribuciones Linux `x86_64`.
   - Mantener un consumo mínimo de memoria y CPU en reposo cuando opera como servicio de usuario (`systemd --user`).
2. **Captura reactiva y estrictamente solo-audio:**
   - Detectar sesiones activas escuchando eventos de PipeWire (`pw-dump -m`) sin *polling* innecesario ni falsos positivos ante reproducción pasiva de multimedia.
   - Grabar exclusivamente audio en estéreo con canales separados (Izquierdo = micrófono local; Derecho = monitor de audio remoto), evitando captura de pantalla o video.
   - Soportar ventana de *debounce* inicial, ventana de gracia por reconexión, descarte automático de sesiones demasiado breves y re-enlace automático ante cambios de dispositivo de audio.
3. **Telemetría activa de pérdida de señal:**
   - Analizar en memoria los niveles RMS/dBFS de ambos canales y notificar al escritorio ante: silencio digital/mute del micrófono, ausencia inicial de señal remota, asimetría prolongada entre canales o inactividad total prolongada (auto-cierre).
4. **Procesamiento post-sesión desacoplado y 100% local:**
   - Ejecutar transcripción y resumen de forma secuencial una vez finalizada la captura, priorizando motores open source externos (ASR vía CLI con modelos locales cuantizados y LLM vía API HTTP compatible con OpenAI).
   - Degradar con elegancia si no hay servidor LLM disponible: guardar siempre la transcripción completa y permitir generar el acta posteriormente.
5. **Portabilidad por perfiles de configuración:**
   - Soportar perfiles diferenciados (ej. `desktop` con aceleración GPU Vulkan y `laptop` ligero en CPU/iGPU) almacenados fuera del repositorio en rutas estándar XDG (`~/.config/acta/`).

---

## 3. Reglas estrictas de higiene, privacidad y licencia

- **Licencia obligatoria:** Todo archivo fuente nuevo debe incluir encabezado SPDX `GPL-3.0-or-later` y mantenerse compatible con GNU GPL v3.0+. No incrustar binarios ni pesos de modelos de terceros en el repositorio.
- **Cero datos personales o de entornos concretos:** Nunca incluir en código, pruebas, comentarios ni documentación: nombres de clientes u organizaciones, nombres de sistemas internos, direcciones IP privadas, nombres de host, rutas absolutas de usuario ni archivos de audio o transcripciones reales.
- **Compilación limpia:** Compilar siempre con `CGO_ENABLED=0` y `-trimpath` para no incrustar rutas locales del equipo en el binario.
- **Verificación antes de cada commit:** Ejecutar la batería de pruebas (`go test ./...`) y revisar que no existan binarios compilados, audios temporales ni cadenas sensibles en el árbol de trabajo.
