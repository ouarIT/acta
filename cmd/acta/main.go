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
	"strings"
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
		fmt.Fprintf(os.Stderr, "Unknown subcommand: %s\n\n", sub)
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
Local daemon that turns meetings into transcripts and actionable minutes
(PipeWire + Cohere Transcribe 2 + local LLM, 100%% offline).

Usage:
  acta <command> [options]

Commands:
  init [--profile desktop|laptop] [--lang en|es|auto] [--diarize] [--force]   Create ~/.config/acta/config.json
  doctor                                                                      Verify PipeWire, CrispASR, GGUF models, and local LLM
  daemon                                                     Run the automatic daemon (typically via systemd --user)
  status                                                     Show daemon state, dBFS signal levels, and queue
  pause [duration]                                           Pause automatic recording (e.g. 'acta pause 30m')
  resume                                                     Resume automatic call monitoring
  stop                                                       Stop the active recording and process it immediately
  import <file> [--stereo-split] [--name topic]              Transcribe and summarize an existing media file
  summarize <folder>                                         Generate or regenerate README.md and minutes with local LLM
`, version)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	profile := fs.String("profile", "desktop", "Configuration profile: desktop or laptop")
	lang := fs.String("lang", "en", "Default language for ASR and meeting minutes: en, es, or auto")
	diarize := fs.Bool("diarize", false, "Enable optional local speaker diarization (no persistent biometrics)")
	archiveMono := fs.Bool("archive-mono", true, "Mix archived recording to centered mono after stereo transcription")
	extraApps := fs.String("extra-apps", "", "Comma-separated additional apps to include in allowed_apps (e.g. discord)")
	gpuBackend := fs.String("gpu-backend", "", "Override ASR GPU backend (vulkan, cpu, or auto)")
	force := fs.Bool("force", false, "Overwrite existing configuration file")
	_ = fs.Parse(args)

	path := config.ConfigPath()
	if !*force {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("%s already exists (use --force to overwrite)", path)
		}
	}

	var cfg *config.Config
	switch *profile {
	case "desktop":
		cfg = config.DefaultDesktopConfig()
	case "laptop":
		cfg = config.DefaultLaptopConfig()
	default:
		return fmt.Errorf("invalid profile %q (use 'desktop' or 'laptop')", *profile)
	}

	if err := cfg.ApplyLanguage(*lang); err != nil {
		return err
	}
	cfg.ASRDiarize = *diarize
	cfg.ArchiveAudioMono = *archiveMono
	if gb := strings.ToLower(strings.TrimSpace(*gpuBackend)); gb != "" {
		cfg.ASRGpuBackend = gb
	}
	if strings.TrimSpace(*extraApps) != "" {
		existing := make(map[string]struct{}, len(cfg.AllowedApps))
		for _, a := range cfg.AllowedApps {
			existing[strings.ToLower(a)] = struct{}{}
		}
		for _, part := range strings.Split(*extraApps, ",") {
			app := strings.ToLower(strings.TrimSpace(part))
			if app == "" {
				continue
			}
			if _, ok := existing[app]; !ok {
				cfg.AllowedApps = append(cfg.AllowedApps, app)
				existing[app] = struct{}{}
			}
		}
	}

	if err := config.Save(cfg, path); err != nil {
		return err
	}
	fmt.Printf("Configuration created (%s, lang=%s/%s): %s\n", cfg.Profile, cfg.ASRLanguage, cfg.SummaryLanguage, path)
	fmt.Printf("  ASR Model    : %s\n", cfg.ASRModelPath)
	fmt.Printf("  Diarization  : %v\n", cfg.ASRDiarize)
	fmt.Printf("  Archive mono : %v\n", cfg.ArchiveAudioMono)
	fmt.Printf("  Output       : %s\n", cfg.OutputDir)
	return nil
}

func cmdDoctor(args []string) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}

	fmt.Printf("=== acta doctor (profile: %s, lang: %s/%s) ===\n", cfg.Profile, cfg.ASRLanguage, cfg.SummaryLanguage)
	fmt.Printf("Config     : %s\n", config.ConfigPath())
	fmt.Printf("Spool dir  : %s\n", config.SpoolDir())
	fmt.Printf("Output dir : %s\n\n", cfg.OutputDir)

	fmt.Println("[1] System tools")
	bins := []string{"pw-dump", "pactl", "ffmpeg", "ffprobe", "notify-send", cfg.ASRBinary}
	allOK := true
	for _, b := range bins {
		p, err := exec.LookPath(b)
		if err != nil {
			fmt.Printf("  [FAIL] %-12s -> not found in PATH\n", b)
			allOK = false
		} else {
			fmt.Printf("  [OK]   %-12s -> %s\n", b, p)
		}
	}

	fmt.Println("\n[2] ASR & diarization models (GGUF)")
	if info, err := os.Stat(cfg.ASRModelPath); err != nil {
		fmt.Printf("  [FAIL] %s (not found)\n", cfg.ASRModelPath)
		allOK = false
	} else {
		fmt.Printf("  [OK]   %s (%.1f MB, backend=%s, gpu=%s)\n",
			cfg.ASRModelPath, float64(info.Size())/1e6, cfg.ASRBackend, cfg.ASRGpuBackend)
	}
	if cfg.ASRDiarize {
		if strings.TrimSpace(cfg.ASRDiarizeModelPath) != "" {
			if info, err := os.Stat(cfg.ASRDiarizeModelPath); err != nil {
				fmt.Printf("  [FAIL] Diarization: %s (not found; required when asr_diarize=true)\n", cfg.ASRDiarizeModelPath)
				allOK = false
			} else {
				fmt.Printf("  [OK]   Diarization: %s (%.1f MB, method=sortformer)\n",
					cfg.ASRDiarizeModelPath, float64(info.Size())/1e6)
			}
		} else {
			fmt.Println("  [OK]   Diarization: session-scoped clustering (--diarize-speakers, no biometric DB)")
		}
	} else {
		fmt.Println("  [INFO] Diarization: disabled (set asr_diarize=true in config.json to enable)")
	}

	fmt.Println("\n[3] Current PipeWire audio")
	micSrc, sinkMon := pipewire.ResolvePulseDefaults()
	muted := pipewire.IsDefaultSourceMuted()
	fmt.Printf("  Microphone (L) : %s (muted=%v)\n", micSrc, muted)
	fmt.Printf("  Monitor    (R) : %s\n", sinkMon)

	fmt.Println("\n[4] Local / LAN LLM servers (for minutes & action items)")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	statuses := llm.ProbeEndpoints(ctx, cfg.LLMEndpoints)
	anyLLM := false
	for _, st := range statuses {
		if st.Reachable {
			fmt.Printf("  [OK]   %-16s (%s) -> model: %s\n", st.Name, st.BaseURL, st.Model)
			anyLLM = true
		} else {
			fmt.Printf("  [WARN] %-16s (%s) -> unreachable (%s)\n", st.Name, st.BaseURL, st.Error)
		}
	}
	if !anyLLM {
		fmt.Println("  Note: Without an active LLM server, 'acta' still saves the full transcript and you can run 'acta summarize <folder>' later.")
	}

	if !allOK {
		return fmt.Errorf("missing critical dependencies (check items marked [FAIL])")
	}
	fmt.Println("\nEverything is ready to run 100% locally.")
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
	fmt.Printf("State      : %s (profile: %s)\n", st.State, st.Profile)
	if st.ActiveApp != "" {
		fmt.Printf("Active app : %s\n", st.ActiveApp)
	}
	if st.PausedUntil != nil {
		fmt.Printf("Paused     : until %s\n", st.PausedUntil.Format("15:04:05"))
	}
	if st.Telemetry != nil {
		t := st.Telemetry
		fmt.Printf("Mic signal : %.1f dBFS (voice=%v, dead=%ds)\n", t.MicDBFS, t.MicActive, t.MicDeadSec)
		fmt.Printf("Call audio : %.1f dBFS (voice=%v, dead_air=%ds)\n", t.RemoteDBFS, t.RemoteActive, t.DeadAirSec)
		fmt.Printf("Recorded   : %ds (alerts=%d)\n", t.ElapsedSec, t.AlertsFired)
	}
	if st.ProcessingJob != "" || st.QueuedJobs > 0 {
		fmt.Printf("Queue      : processing=%q, pending=%d\n", st.ProcessingJob, st.QueuedJobs)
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
				return fmt.Errorf("--name requires a value")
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
		return fmt.Errorf("specify a file to import: acta import <file-path> [--stereo-split] [--name topic]")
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
	fmt.Printf("Output folder created: %s\n", outDir)
	return nil
}

func cmdSummarize(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("specify the session folder: acta summarize <folder>")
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
	fmt.Printf("Meeting minutes updated in: %s\n", folder)
	return nil
}
