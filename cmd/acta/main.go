// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/daemon"
	"github.com/ouarIT/acta/internal/llm"
	"github.com/ouarIT/acta/internal/notify"
	"github.com/ouarIT/acta/internal/pipewire"
	"github.com/ouarIT/acta/internal/pipeline"
)

const version = "0.1.0"

func main() {
	log.SetFlags(log.Ldate | log.Ltime)

	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "init":
		err = cmdInit(args)
	case "doctor":
		err = cmdDoctor(args)
	case "daemon":
		err = cmdDaemon(args)
	case "status":
		err = cmdStatus()
	case "pause":
		err = cmdPause(args)
	case "resume":
		err = cmdSimpleIPC("resume")
	case "stop":
		err = cmdSimpleIPC("stop")
	case "import":
		err = cmdImport(args)
	case "summarize":
		err = cmdSummarize(args)
	case "version", "-v", "--version":
		fmt.Printf("acta v%s (Acta, non verba — GPL-3.0-or-later)\n", version)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "Subcomando desconocido: %s\n\n", sub)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`acta v%s — Acta, non verba
Demonio local para convertir reuniones en transcripciones y acuerdos accionables
(PipeWire + Cohere Transcribe 2 + LLM local, 100%% offline).

Uso:
  acta <comando> [opciones]

Comandos:
  init [--profile desktop|laptop] [--force]   Crea ~/.config/acta/config.json
  doctor                                      Verifica PipeWire, CrispASR, modelos GGUF y LLM local
  daemon                                      Ejecuta el demonio automático (uso normal con systemd --user)
  status                                      Muestra estado actual, niveles dBFS de señal y cola
  pause [duración]                            Pausa la grabación automática (ej: 'acta pause 30m')
  resume                                      Reanuda la vigilancia automática
  stop                                        Detiene la grabación en curso y la procesa de inmediato
  import <archivo> [--stereo-split] [--name]  Transcribe y resume un archivo existente (.mp4/.opus/.wav)
  summarize <carpeta>                         Genera/regenera README.md y acuerdos.md con el LLM local
`, version)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	profile := fs.String("profile", "desktop", "Perfil de configuración: desktop o laptop")
	force := fs.Bool("force", false, "Sobrescribir archivo de configuración existente")
	_ = fs.Parse(args)

	path := config.ConfigPath()
	if !*force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("ya existe %s (usa --force para sobrescribir)", path)
		}
	}

	var cfg *config.Config
	switch *profile {
	case "desktop":
		cfg = config.DefaultDesktopConfig()
	case "laptop":
		cfg = config.DefaultLaptopConfig()
	default:
		return fmt.Errorf("perfil inválido %q (usa 'desktop' o 'laptop')", *profile)
	}

	if err := config.Save(cfg, path); err != nil {
		return err
	}
	fmt.Printf("Configuración creada (%s): %s\n", cfg.Profile, path)
	fmt.Printf("  Modelo ASR : %s\n", cfg.ASRModelPath)
	fmt.Printf("  Salida     : %s\n", cfg.OutputDir)
	return nil
}

func cmdDoctor(args []string) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}

	fmt.Printf("=== acta doctor (perfil: %s) ===\n", cfg.Profile)
	fmt.Printf("Configuración : %s\n", config.ConfigPath())
	fmt.Printf("Salida actas  : %s\n\n", cfg.OutputDir)

	fmt.Println("[1] Herramientas del sistema")
	bins := []string{"pw-dump", "pactl", "ffmpeg", "ffprobe", "notify-send", cfg.ASRBinary}
	allOK := true
	for _, b := range bins {
		p, err := exec.LookPath(b)
		if err != nil {
			fmt.Printf("  [FALLO] %-12s -> no encontrado en PATH\n", b)
			allOK = false
		} else {
			fmt.Printf("  [OK]    %-12s -> %s\n", b, p)
		}
	}

	fmt.Println("\n[2] Modelo ASR (Cohere Transcribe 2 GGUF)")
	if info, err := os.Stat(cfg.ASRModelPath); err != nil {
		fmt.Printf("  [FALLO] %s (no existe)\n", cfg.ASRModelPath)
		allOK = false
	} else {
		fmt.Printf("  [OK]    %s (%.1f MB, backend=%s, gpu=%s)\n",
			cfg.ASRModelPath, float64(info.Size())/1e6, cfg.ASRBackend, cfg.ASRGpuBackend)
	}

	fmt.Println("\n[3] Audio PipeWire actual")
	micSrc, sinkMon := pipewire.ResolvePulseDefaults()
	muted := pipewire.IsDefaultSourceMuted()
	fmt.Printf("  Micrófono (L) : %s (muted=%v)\n", micSrc, muted)
	fmt.Printf("  Monitor   (R) : %s\n", sinkMon)

	fmt.Println("\n[4] Servidores LLM locales / LAN (para minutas y acuerdos)")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	statuses := llm.ProbeEndpoints(ctx, cfg.LLMEndpoints)
	anyLLM := false
	for _, st := range statuses {
		if st.Reachable {
			fmt.Printf("  [OK]    %-16s (%s) -> modelo: %s\n", st.Name, st.BaseURL, st.Model)
			anyLLM = true
		} else {
			fmt.Printf("  [AVISO] %-16s (%s) -> inaccesible (%s)\n", st.Name, st.BaseURL, st.Error)
		}
	}
	if !anyLLM {
		fmt.Println("  Nota: Sin LLM activo, 'acta' guardará la transcripción completa y podrás ejecutar 'acta summarize <carpeta>' después.")
	}

	if !allOK {
		return fmt.Errorf("faltan dependencias críticas (revisa los elementos marcados [FALLO])")
	}
	fmt.Println("\nTodo listo para operar 100% local.")
	return nil
}

func cmdDaemon(args []string) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	d := daemon.New(cfg)
	return d.Run(ctx)
}

func cmdStatus() error {
	resp, err := daemon.SendIPC(daemon.IPCRequest{Action: "status"})
	if err != nil {
		return err
	}
	st := resp.Status
	fmt.Printf("Estado     : %s (perfil: %s)\n", st.State, st.Profile)
	if st.ActiveApp != "" {
		fmt.Printf("App activa : %s\n", st.ActiveApp)
	}
	if st.PausedUntil != nil {
		fmt.Printf("Pausado    : hasta %s\n", st.PausedUntil.Format("15:04:05"))
	}
	if st.Telemetry != nil {
		t := st.Telemetry
		fmt.Printf("Señal Mic  : %.1f dBFS (voz=%v, sin_señal=%ds)\n", t.MicDBFS, t.MicActive, t.MicDeadSec)
		fmt.Printf("Señal Call : %.1f dBFS (voz=%v, silencio_total=%ds)\n", t.RemoteDBFS, t.RemoteActive, t.DeadAirSec)
		fmt.Printf("Grabado    : %ds (alertas=%d)\n", t.ElapsedSec, t.AlertsFired)
	}
	if st.ProcessingJob != "" || st.QueuedJobs > 0 {
		fmt.Printf("Cola       : procesando=%q, pendientes=%d\n", st.ProcessingJob, st.QueuedJobs)
	}
	fmt.Printf("Audio      : mic=%s (muted=%v) | sink=%s\n", st.DefaultSource, st.SourceMuted, st.DefaultSink)
	return nil
}

func cmdPause(args []string) error {
	dur := ""
	if len(args) > 0 {
		dur = args[0]
	}
	resp, err := daemon.SendIPC(daemon.IPCRequest{Action: "pause", Duration: dur})
	if err != nil {
		return err
	}
	fmt.Println(resp.Message)
	return nil
}

func cmdSimpleIPC(action string) error {
	resp, err := daemon.SendIPC(daemon.IPCRequest{Action: action})
	if err != nil {
		return err
	}
	fmt.Println(resp.Message)
	return nil
}

func cmdImport(args []string) error {
	var stereoSplit bool
	var customName string
	var positional []string

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--stereo-split", "-stereo-split":
			stereoSplit = true
		case "--name", "-name":
			if i+1 >= len(args) {
				return fmt.Errorf("--name requiere un valor")
			}
			i++
			customName = args[i]
		default:
			if len(args[i]) > 7 && args[i][:7] == "--name=" {
				customName = args[i][7:]
			} else {
				positional = append(positional, args[i])
			}
		}
	}

	if len(positional) < 1 {
		return fmt.Errorf("especifica el archivo a importar: acta import <ruta-archivo> [--stereo-split] [--name tema]")
	}
	inputPath, err := filepath.Abs(positional[0])
	if err != nil {
		return err
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	worker := pipeline.NewWorker(cfg, notify.New(false))
	outDir, err := worker.ProcessNow(ctx, pipeline.Job{
		AudioPath:   inputPath,
		AppName:     "import-" + filepath.Base(inputPath),
		CustomName:  customName,
		StartedAt:   time.Now(),
		StereoSplit: stereoSplit,
		DeleteSrc:   false,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Carpeta generada: %s\n", outDir)
	return nil
}

func cmdSummarize(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("especifica la carpeta del acta: acta summarize <carpeta>")
	}
	folder, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := pipeline.SummarizeFolder(ctx, cfg, folder); err != nil {
		return err
	}
	fmt.Printf("Acta actualizada en: %s\n", folder)
	return nil
}
