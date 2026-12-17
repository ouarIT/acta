// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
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
	"github.com/ouarIT/acta/internal/pipeline"
	"github.com/ouarIT/acta/internal/pipewire"
)

const version = "0.2.0"

type cliDeps struct {
	lookPath            func(string) (string, error)
	resolvePulseDefault func() (string, string)
	isSourceMuted       func() bool
	sendIPC             func(daemon.IPCRequest) (*daemon.IPCResponse, error)
	runDaemon           func(context.Context, *config.Config) error
	processImport       func(context.Context, *config.Config, pipeline.Job) (string, error)
	summarizeFolder     func(context.Context, *config.Config, string) error
	now                 func() time.Time
}

func defaultCLIDeps() cliDeps {
	return cliDeps{
		lookPath:            exec.LookPath,
		resolvePulseDefault: pipewire.ResolvePulseDefaults,
		isSourceMuted:       pipewire.IsDefaultSourceMuted,
		sendIPC:             daemon.SendIPC,
		runDaemon: func(ctx context.Context, cfg *config.Config) error {
			return daemon.New(cfg).Run(ctx)
		},
		processImport: func(ctx context.Context, cfg *config.Config, job pipeline.Job) (string, error) {
			worker := pipeline.NewWorker(cfg, notify.New(false))
			return worker.ProcessNow(ctx, job)
		},
		summarizeFolder: pipeline.SummarizeFolder,
		now:             time.Now,
	}
}

func main() {
	log.SetFlags(log.Ldate | log.Ltime)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, defaultCLIDeps()))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, deps cliDeps) int {
	if len(args) < 1 {
		printUsage(stdout)
		return 1
	}

	sub := args[0]
	subArgs := args[1:]

	var err error
	switch sub {
	case "init":
		err = cmdInit(subArgs, stdout, stderr)
	case "doctor":
		err = cmdDoctor(ctx, subArgs, stdout, deps)
	case "daemon":
		err = cmdDaemon(ctx, subArgs, deps)
	case "status":
		err = cmdStatus(stdout, deps)
	case "pause":
		err = cmdPause(subArgs, stdout, deps)
	case "resume":
		err = cmdSimpleIPC("resume", stdout, deps)
	case "stop":
		err = cmdSimpleIPC("stop", stdout, deps)
	case "import":
		err = cmdImport(ctx, subArgs, stdout, deps)
	case "summarize":
		err = cmdSummarize(ctx, subArgs, stdout, deps)
	case "version", "-v", "--version":
		fmt.Fprintf(stdout, "acta v%s (Acta, non verba — GPL-3.0-or-later)\n", version)
	case "help", "-h", "--help":
		printUsage(stdout)
	default:
		fmt.Fprintf(stderr, "Unknown subcommand: %s\n\n", sub)
		printUsage(stderr)
		return 1
	}

	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `acta v%s — Acta, non verba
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

func cmdInit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	profile := fs.String("profile", "desktop", "Configuration profile: desktop or laptop")
	lang := fs.String("lang", "en", "Default language for ASR and meeting minutes: en, es, or auto")
	diarize := fs.Bool("diarize", false, "Enable optional local speaker diarization (no persistent biometrics)")
	archiveMono := fs.Bool("archive-mono", true, "Mix archived recording to centered mono after stereo transcription")
	extraApps := fs.String("extra-apps", "", "Comma-separated additional apps to include in allowed_apps (e.g. discord)")
	gpuBackend := fs.String("gpu-backend", "", "Override ASR GPU backend (vulkan, cpu, or auto)")
	force := fs.Bool("force", false, "Overwrite existing configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}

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
	fmt.Fprintf(stdout, "Configuration created (%s, lang=%s/%s): %s\n", cfg.Profile, cfg.ASRLanguage, cfg.SummaryLanguage, path)
	fmt.Fprintf(stdout, "  ASR Model    : %s\n", cfg.ASRModelPath)
	fmt.Fprintf(stdout, "  Diarization  : %v\n", cfg.ASRDiarize)
	fmt.Fprintf(stdout, "  Archive mono : %v\n", cfg.ArchiveAudioMono)
	fmt.Fprintf(stdout, "  Output       : %s\n", cfg.OutputDir)
	return nil
}

func cmdDoctor(ctx context.Context, _ []string, stdout io.Writer, deps cliDeps) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "=== acta doctor (profile: %s, lang: %s/%s) ===\n", cfg.Profile, cfg.ASRLanguage, cfg.SummaryLanguage)
	fmt.Fprintf(stdout, "Config     : %s\n", config.ConfigPath())
	fmt.Fprintf(stdout, "Spool dir  : %s\n", config.SpoolDir())
	fmt.Fprintf(stdout, "Output dir : %s\n\n", cfg.OutputDir)

	fmt.Fprintln(stdout, "[1] System tools")
	bins := []string{"pw-dump", "pactl", "ffmpeg", "ffprobe", "notify-send", cfg.ASRBinary}
	allOK := true
	for _, b := range bins {
		p, err := deps.lookPath(b)
		if err != nil {
			fmt.Fprintf(stdout, "  [FAIL] %-12s -> not found in PATH\n", b)
			allOK = false
		} else {
			fmt.Fprintf(stdout, "  [OK]   %-12s -> %s\n", b, p)
		}
	}

	fmt.Fprintln(stdout, "\n[2] ASR & diarization models (GGUF)")
	if info, err := os.Stat(cfg.ASRModelPath); err != nil {
		fmt.Fprintf(stdout, "  [FAIL] %s (not found)\n", cfg.ASRModelPath)
		allOK = false
	} else {
		fmt.Fprintf(stdout, "  [OK]   %s (%.1f MB, backend=%s, gpu=%s)\n",
			cfg.ASRModelPath, float64(info.Size())/1e6, cfg.ASRBackend, cfg.ASRGpuBackend)
	}
	if cfg.ASRDiarize {
		if strings.TrimSpace(cfg.ASRDiarizeModelPath) != "" {
			if info, err := os.Stat(cfg.ASRDiarizeModelPath); err != nil {
				fmt.Fprintf(stdout, "  [FAIL] Diarization: %s (not found; required when asr_diarize=true)\n", cfg.ASRDiarizeModelPath)
				allOK = false
			} else {
				fmt.Fprintf(stdout, "  [OK]   Diarization: %s (%.1f MB, method=sortformer)\n",
					cfg.ASRDiarizeModelPath, float64(info.Size())/1e6)
			}
		} else {
			fmt.Fprintln(stdout, "  [OK]   Diarization: session-scoped clustering (--diarize-speakers, no biometric DB)")
		}
	} else {
		fmt.Fprintln(stdout, "  [INFO] Diarization: disabled (set asr_diarize=true in config.json to enable)")
	}

	fmt.Fprintln(stdout, "\n[3] Current PipeWire audio")
	micSrc, sinkMon := deps.resolvePulseDefault()
	muted := deps.isSourceMuted()
	fmt.Fprintf(stdout, "  Microphone (L) : %s (muted=%v)\n", micSrc, muted)
	fmt.Fprintf(stdout, "  Monitor    (R) : %s\n", sinkMon)

	fmt.Fprintln(stdout, "\n[4] Local / LAN LLM servers (for minutes & action items)")
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	statuses := llm.ProbeEndpoints(probeCtx, cfg.LLMEndpoints)
	anyLLM := false
	for _, st := range statuses {
		if st.Reachable {
			fmt.Fprintf(stdout, "  [OK]   %-16s (%s) -> model: %s\n", st.Name, st.BaseURL, st.Model)
			anyLLM = true
		} else {
			fmt.Fprintf(stdout, "  [WARN] %-16s (%s) -> unreachable (%s)\n", st.Name, st.BaseURL, st.Error)
		}
	}
	if !anyLLM {
		fmt.Fprintln(stdout, "  Note: Without an active LLM server, 'acta' still saves the full transcript and you can run 'acta summarize <folder>' later.")
	}

	if !allOK {
		return fmt.Errorf("missing critical dependencies (check items marked [FAIL])")
	}
	fmt.Fprintln(stdout, "\nEverything is ready to run 100% locally.")
	return nil
}

func cmdDaemon(ctx context.Context, _ []string, deps cliDeps) error {
	cfg, err := config.Load("")
	if err != nil {
		return err
	}
	return deps.runDaemon(ctx, cfg)
}

func cmdStatus(stdout io.Writer, deps cliDeps) error {
	resp, err := deps.sendIPC(daemon.IPCRequest{Action: "status"})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Message)
	}
	if resp.Status == nil {
		return fmt.Errorf("daemon returned empty status")
	}
	st := resp.Status
	fmt.Fprintf(stdout, "State      : %s (profile: %s)\n", st.State, st.Profile)
	if st.ActiveApp != "" {
		fmt.Fprintf(stdout, "Active app : %s\n", st.ActiveApp)
	}
	if st.PausedUntil != nil {
		fmt.Fprintf(stdout, "Paused     : until %s\n", st.PausedUntil.Format("15:04:05"))
	}
	if st.Telemetry != nil {
		t := st.Telemetry
		fmt.Fprintf(stdout, "Mic signal : %.1f dBFS (voice=%v, dead=%ds)\n", t.MicDBFS, t.MicActive, t.MicDeadSec)
		fmt.Fprintf(stdout, "Call audio : %.1f dBFS (voice=%v, dead_air=%ds)\n", t.RemoteDBFS, t.RemoteActive, t.DeadAirSec)
		fmt.Fprintf(stdout, "Recorded   : %ds (alerts=%d)\n", t.ElapsedSec, t.AlertsFired)
	}
	if st.ProcessingJob != "" || st.QueuedJobs > 0 {
		fmt.Fprintf(stdout, "Queue      : processing=%q, pending=%d\n", st.ProcessingJob, st.QueuedJobs)
	}
	fmt.Fprintf(stdout, "Audio      : mic=%s (muted=%v) | sink=%s\n", st.DefaultSource, st.SourceMuted, st.DefaultSink)
	return nil
}

func cmdPause(args []string, stdout io.Writer, deps cliDeps) error {
	dur := ""
	if len(args) > 0 {
		dur = args[0]
	}
	resp, err := deps.sendIPC(daemon.IPCRequest{Action: "pause", Duration: dur})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Message)
	}
	fmt.Fprintln(stdout, resp.Message)
	return nil
}

func cmdSimpleIPC(action string, stdout io.Writer, deps cliDeps) error {
	resp, err := deps.sendIPC(daemon.IPCRequest{Action: action})
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("%s", resp.Message)
	}
	fmt.Fprintln(stdout, resp.Message)
	return nil
}

func parseImportArgs(args []string) (inputFile string, customName string, stereoSplit bool, err error) {
	var positional []string
	endOfFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endOfFlags {
			switch {
			case arg == "--":
				endOfFlags = true
				continue
			case arg == "--stereo-split" || arg == "-stereo-split":
				stereoSplit = true
				continue
			case arg == "--name" || arg == "-name":
				if i+1 >= len(args) {
					return "", "", false, fmt.Errorf("--name requires a value")
				}
				i++
				if strings.TrimSpace(args[i]) == "" {
					return "", "", false, fmt.Errorf("--name requires a non-empty value")
				}
				customName = args[i]
				continue
			case strings.HasPrefix(arg, "--name="):
				val := strings.TrimPrefix(arg, "--name=")
				if strings.TrimSpace(val) == "" {
					return "", "", false, fmt.Errorf("--name requires a non-empty value")
				}
				customName = val
				continue
			case strings.HasPrefix(arg, "-name="):
				val := strings.TrimPrefix(arg, "-name=")
				if strings.TrimSpace(val) == "" {
					return "", "", false, fmt.Errorf("--name requires a non-empty value")
				}
				customName = val
				continue
			case strings.HasPrefix(arg, "-") && arg != "-":
				return "", "", false, fmt.Errorf("unknown flag %q", arg)
			}
		}
		positional = append(positional, arg)
	}

	if len(positional) < 1 {
		return "", "", false, fmt.Errorf("specify a file to import: acta import <file-path> [--stereo-split] [--name topic]")
	}
	return positional[0], customName, stereoSplit, nil
}

func cmdImport(ctx context.Context, args []string, stdout io.Writer, deps cliDeps) error {
	fileArg, customName, stereoSplit, err := parseImportArgs(args)
	if err != nil {
		return err
	}
	inputPath, err := filepath.Abs(fileArg)
	if err != nil {
		return err
	}
	cfg, err := config.Load("")
	if err != nil {
		return err
	}

	outDir, err := deps.processImport(ctx, cfg, pipeline.Job{
		AudioPath:   inputPath,
		AppName:     "import-" + filepath.Base(inputPath),
		CustomName:  customName,
		StartedAt:   deps.now(),
		StereoSplit: stereoSplit,
		DeleteSrc:   false,
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Output folder created: %s\n", outDir)
	return nil
}

func cmdSummarize(ctx context.Context, args []string, stdout io.Writer, deps cliDeps) error {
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

	if err := deps.summarizeFolder(ctx, cfg, folder); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Meeting minutes updated in: %s\n", folder)
	return nil
}
