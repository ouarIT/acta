// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
	"github.com/ouarIT/acta/internal/daemon"
	"github.com/ouarIT/acta/internal/pipeline"
	"github.com/ouarIT/acta/internal/signal"
)

func isolateXDG(t *testing.T) (cfgHome, dataHome, runtimeDir string) {
	t.Helper()
	base := t.TempDir()
	cfgHome = filepath.Join(base, "cfg")
	dataHome = filepath.Join(base, "data")
	// Short dir for Linux 108-byte UNIX socket sun_path limit.
	rt, err := os.MkdirTemp("", "acta-cli-*")
	if err != nil {
		t.Fatalf("create short runtime dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rt) })

	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_RUNTIME_DIR", rt)
	return cfgHome, dataHome, rt
}

func TestRun_RootDispatchAndExitCodes(t *testing.T) {
	deps := defaultCLIDeps()

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "no args prints usage and returns 1",
			args:       nil,
			wantCode:   1,
			wantStdout: "Usage:",
		},
		{
			name:       "unknown subcommand returns 1 with stderr message",
			args:       []string{"unknown-cmd"},
			wantCode:   1,
			wantStderr: "Unknown subcommand: unknown-cmd",
		},
		{
			name:       "version subcommand returns 0",
			args:       []string{"version"},
			wantCode:   0,
			wantStdout: "acta v" + version,
		},
		{
			name:       "-v flag returns 0",
			args:       []string{"-v"},
			wantCode:   0,
			wantStdout: "GPL-3.0-or-later",
		},
		{
			name:       "help flag returns 0",
			args:       []string{"--help"},
			wantCode:   0,
			wantStdout: "Commands:",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run(context.Background(), tc.args, &out, &errOut, deps)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, out.String(), errOut.String())
			}
			if tc.wantStdout != "" && !strings.Contains(out.String(), tc.wantStdout) {
				t.Errorf("stdout %q does not contain %q", out.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(errOut.String(), tc.wantStderr) {
				t.Errorf("stderr %q does not contain %q", errOut.String(), tc.wantStderr)
			}
		})
	}
}

func TestCmdInit_ProfilesFlagsExtraAppsAndOverwriteGuard(t *testing.T) {
	isolateXDG(t)
	deps := defaultCLIDeps()

	// 1. Unknown flag must return exit 1 cleanly (not kill test via flag.ExitOnError - B7).
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"init", "--bogus-flag"}, &out, &errOut, deps); code != 1 {
		t.Fatalf("unknown flag should return 1, got %d", code)
	}

	// 2. Invalid profile and invalid lang rejected cleanly without creating config.json.
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"init", "--profile", "server"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "invalid profile") {
		t.Fatalf("invalid profile: code=%d stderr=%q", code, errOut.String())
	}
	if _, err := os.Stat(config.ConfigPath()); !os.IsNotExist(err) {
		t.Fatal("failed init must not create config.json")
	}

	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"init", "--lang", "fr"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "unsupported language") {
		t.Fatalf("invalid lang: code=%d stderr=%q", code, errOut.String())
	}

	// 3. Valid laptop profile with extra-apps normalization & deduplication.
	out.Reset()
	errOut.Reset()
	code := run(context.Background(), []string{
		"init",
		"--profile", "laptop",
		"--lang", "es",
		"--diarize",
		"--archive-mono=false",
		"--gpu-backend", "CPU",
		"--extra-apps", " Discord , slack , , SIGNAL , discord ",
	}, &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("valid init failed: code=%d stderr=%q", code, errOut.String())
	}

	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("load created config: %v", err)
	}
	if cfg.Profile != "laptop" || cfg.ASRLanguage != "es" || cfg.SummaryLanguage != "es" ||
		!cfg.ASRDiarize || cfg.ArchiveAudioMono || cfg.ASRGpuBackend != "cpu" {
		t.Fatalf("unexpected persisted config: %+v", cfg)
	}

	// Verify discord and signal added once each, and existing "slack" not duplicated.
	counts := map[string]int{}
	for _, a := range cfg.AllowedApps {
		counts[a]++
	}
	if counts["discord"] != 1 || counts["signal"] != 1 || counts["slack"] != 1 {
		t.Fatalf("extra-apps deduplication failed: counts=%v apps=%v", counts, cfg.AllowedApps)
	}

	// 4. Second init WITHOUT --force MUST refuse and leave existing config intact.
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"init", "--profile", "desktop"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "already exists") {
		t.Fatalf("overwrite without --force should fail: code=%d stderr=%q", code, errOut.String())
	}
	stillLaptop, err := config.Load("")
	if err != nil || stillLaptop.Profile != "laptop" {
		t.Fatalf("refused init modified existing config: %+v err=%v", stillLaptop, err)
	}

	// 5. Second init WITH --force succeeds and switches to desktop.
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"init", "--profile", "desktop", "--lang", "auto", "--force"}, &out, &errOut, deps); code != 0 {
		t.Fatalf("init --force failed: code=%d stderr=%q", code, errOut.String())
	}
	nowDesktop, err := config.Load("")
	if err != nil || nowDesktop.Profile != "desktop" || nowDesktop.ASRLanguage != "auto" || nowDesktop.SummaryLanguage != "auto" {
		t.Fatalf("expected desktop/auto after --force, got %+v err=%v", nowDesktop, err)
	}
}

func TestDoctor_OfflineFirstMatrixAndDependencyFailures(t *testing.T) {
	_, dataHome, _ := isolateXDG(t)

	// Start a mock OpenAI-compatible local LLM endpoint.
	liveLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"local-test-model"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer liveLLM.Close()

	// Create a closed endpoint to guarantee deterministic "unreachable" LLM testing.
	deadLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := deadLLM.URL + "/v1"
	deadLLM.Close()

	asrModel := filepath.Join(dataHome, "acta", "models", "test-asr.gguf")
	diarModel := filepath.Join(dataHome, "acta", "models", "test-diar.gguf")
	if err := os.MkdirAll(filepath.Dir(asrModel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(asrModel, []byte("gguf-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diarModel, []byte("sortformer-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseDeps := func(missingBin string) cliDeps {
		d := defaultCLIDeps()
		d.lookPath = func(bin string) (string, error) {
			if bin == missingBin {
				return "", exec.ErrNotFound
			}
			return "/usr/bin/" + bin, nil
		}
		d.resolvePulseDefault = func() (string, string) { return "mic.test", "sink.test.monitor" }
		d.isSourceMuted = func() bool { return false }
		return d
	}

	tests := []struct {
		name           string
		mutateCfg      func(*config.Config)
		missingBin     string
		wantCode       int
		wantOutContain []string
	}{
		{
			name: "all deps ready with live local LLM returns 0",
			mutateCfg: func(c *config.Config) {
				c.ASRModelPath = asrModel
				c.ASRDiarize = true
				c.ASRDiarizeModelPath = diarModel
				c.LLMEndpoints = []config.LLMEndpoint{{Name: "local", BaseURL: liveLLM.URL + "/v1", Model: "auto"}}
			},
			wantCode:       0,
			wantOutContain: []string{"[OK]", "method=sortformer", "local-test-model", "Everything is ready"},
		},
		{
			// Critical offline-first invariant (kills M7): unreachable LLM is WARN only, MUST still exit 0!
			name: "unreachable LLM degrades gracefully with WARN and returns 0",
			mutateCfg: func(c *config.Config) {
				c.ASRModelPath = asrModel
				c.ASRDiarize = true
				c.ASRDiarizeModelPath = "" // session-scoped clustering mode
				c.LLMEndpoints = []config.LLMEndpoint{{Name: "offline", BaseURL: deadURL, Model: "auto"}}
			},
			wantCode:       0,
			wantOutContain: []string{"--diarize-speakers", "[WARN]", "acta summarize <folder>", "Everything is ready"},
		},
		{
			name: "missing critical binary pw-dump fails with exit 1",
			mutateCfg: func(c *config.Config) {
				c.ASRModelPath = asrModel
				c.LLMEndpoints = nil
			},
			missingBin:     "pw-dump",
			wantCode:       1,
			wantOutContain: []string{"[FAIL] pw-dump"},
		},
		{
			name: "missing ASR GGUF model fails with exit 1",
			mutateCfg: func(c *config.Config) {
				c.ASRModelPath = filepath.Join(dataHome, "nonexistent.gguf")
				c.LLMEndpoints = nil
			},
			wantCode:       1,
			wantOutContain: []string{"[FAIL]", "nonexistent.gguf"},
		},
		{
			name: "diarization enabled with missing sortformer GGUF fails with exit 1",
			mutateCfg: func(c *config.Config) {
				c.ASRModelPath = asrModel
				c.ASRDiarize = true
				c.ASRDiarizeModelPath = filepath.Join(dataHome, "missing-sortformer.gguf")
				c.LLMEndpoints = nil
			},
			wantCode:       1,
			wantOutContain: []string{"[FAIL] Diarization:", "missing-sortformer.gguf"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultLaptopConfig()
			tc.mutateCfg(cfg)
			if err := config.Save(cfg, ""); err != nil {
				t.Fatalf("save test config: %v", err)
			}

			var out, errOut bytes.Buffer
			code := run(context.Background(), []string{"doctor"}, &out, &errOut, baseDeps(tc.missingBin))
			if code != tc.wantCode {
				t.Fatalf("doctor exit code = %d, want %d\nstdout:\n%s\nstderr:\n%s",
					code, tc.wantCode, out.String(), errOut.String())
			}
			for _, sub := range tc.wantOutContain {
				if !strings.Contains(out.String(), sub) {
					t.Errorf("doctor stdout missing %q:\n%s", sub, out.String())
				}
			}
		})
	}
}

func TestCLI_StatusPauseResumeStopAgainstRealUNIXSocket(t *testing.T) {
	isolateXDG(t)

	// Start a lightweight real UNIX socket IPC responder mimicking the daemon protocol.
	sockPath := config.SocketPath()
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	defer ln.Close()

	pausedUntil := time.Date(2026, 6, 1, 14, 30, 0, 0, time.UTC)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				var req daemon.IPCRequest
				if err := json.NewDecoder(c).Decode(&req); err != nil {
					return
				}
				var resp daemon.IPCResponse
				switch req.Action {
				case "status":
					resp = daemon.IPCResponse{
						OK: true,
						Status: &daemon.StatusResponse{
							State:         daemon.StateRecording,
							Profile:       "desktop",
							ActiveApp:     "firefox",
							PausedUntil:   &pausedUntil,
							ProcessingJob: "call-1.opus",
							QueuedJobs:    1,
							DefaultSource: "usb-mic",
							DefaultSink:   "usb-sink",
							SourceMuted:   false,
							Telemetry: &signal.Telemetry{
								MicDBFS:      -22.5,
								RemoteDBFS:   -18.0,
								MicActive:    true,
								RemoteActive: true,
								ElapsedSec:   125,
								AlertsFired:  1,
							},
						},
					}
				case "pause":
					if req.Duration == "bad" {
						resp = daemon.IPCResponse{OK: false, Message: "invalid pause duration \"bad\""}
					} else {
						resp = daemon.IPCResponse{OK: true, Message: "Paused for " + req.Duration}
					}
				case "resume":
					resp = daemon.IPCResponse{OK: true, Message: "Automatic call monitoring resumed"}
				case "stop":
					resp = daemon.IPCResponse{OK: true, Message: "Recording stopped and queued for processing"}
				}
				_ = json.NewEncoder(c).Encode(resp)
			}(conn)
		}
	}()

	deps := defaultCLIDeps()

	// 1. acta status formats all fields cleanly
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"status"}, &out, &errOut, deps); code != 0 {
		t.Fatalf("status failed: code=%d stderr=%q", code, errOut.String())
	}
	for _, want := range []string{
		"State      : recording (profile: desktop)",
		"Active app : firefox",
		"Paused     : until 14:30:00",
		"Mic signal : -22.5 dBFS",
		"Call audio : -18.0 dBFS",
		"Recorded   : 125s (alerts=1)",
		`Queue      : processing="call-1.opus", pending=1`,
		"Audio      : mic=usb-mic (muted=false) | sink=usb-sink",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status output missing %q:\n%s", want, out.String())
		}
	}

	// 2. acta pause with invalid duration returns non-zero exit code when daemon responds OK=false (B5).
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"pause", "bad"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "invalid pause duration") {
		t.Fatalf("expected exit 1 on IPC OK=false; code=%d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}

	// 3. Valid pause, resume, stop
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"pause", "30m"}, "Paused for 30m"},
		{[]string{"resume"}, "Automatic call monitoring resumed"},
		{[]string{"stop"}, "Recording stopped"},
	} {
		out.Reset()
		errOut.Reset()
		if code := run(context.Background(), tc.args, &out, &errOut, deps); code != 0 || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("cmd %v: code=%d out=%q err=%q", tc.args, code, out.String(), errOut.String())
		}
	}

	// 4. After socket closes, status returns exit 1 with clear error.
	_ = ln.Close()
	_ = os.Remove(sockPath)
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"status"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "does not appear to be running") {
		t.Fatalf("expected daemon-not-running error, got code=%d stderr=%q", code, errOut.String())
	}
}

func TestParseImportArgsAndPreservesOriginalFile(t *testing.T) {
	isolateXDG(t)

	// Table-driven parser tests including B7 regressions (--name= empty & unknown flags)
	tests := []struct {
		name       string
		args       []string
		wantFile   string
		wantName   string
		wantStereo bool
		wantErr    string
	}{
		{
			name:       "positional with flags after file",
			args:       []string{"call.opus", "--stereo-split", "--name", "standup"},
			wantFile:   "call.opus",
			wantName:   "standup",
			wantStereo: true,
		},
		{
			name:       "flags before file with --name=value",
			args:       []string{"--name=design-review", "--stereo-split", "meeting.wav"},
			wantFile:   "meeting.wav",
			wantName:   "design-review",
			wantStereo: true,
		},
		{
			name:     "end-of-flags separator allows leading-dash filename",
			args:     []string{"--name", "dash-file", "--", "-2026-call.opus"},
			wantFile: "-2026-call.opus",
			wantName: "dash-file",
		},
		{
			name:    "missing file returns error",
			args:    []string{"--stereo-split"},
			wantErr: "specify a file to import",
		},
		{
			name:    "--name missing value at end returns error",
			args:    []string{"call.opus", "--name"},
			wantErr: "--name requires a value",
		},
		{
			name:    "empty --name= rejected (B7 off-by-one regression)",
			args:    []string{"--name=", "call.opus"},
			wantErr: "--name requires a non-empty value",
		},
		{
			name:    "unknown flag rejected instead of treated as file path (B7 regression)",
			args:    []string{"--typo-flag", "call.opus"},
			wantErr: `unknown flag "--typo-flag"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, name, stereo, err := parseImportArgs(tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseImportArgs(%v) err = %v, want substring %q", tc.args, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseImportArgs(%v) unexpected err: %v", tc.args, err)
			}
			if f != tc.wantFile || name != tc.wantName || stereo != tc.wantStereo {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", f, name, stereo, tc.wantFile, tc.wantName, tc.wantStereo)
			}
		})
	}

	// Verify cmdImport wires DeleteSrc=false (kills M8: must NEVER delete user's imported file!)
	srcFile := filepath.Join(t.TempDir(), "user-recording.opus")
	if err := os.WriteFile(srcFile, []byte("original-user-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	var captured pipeline.Job
	deps := defaultCLIDeps()
	fixedNow := time.Date(2026, 6, 1, 16, 0, 0, 0, time.UTC)
	deps.now = func() time.Time { return fixedNow }
	deps.processImport = func(_ context.Context, _ *config.Config, job pipeline.Job) (string, error) {
		captured = job
		return "/out/2026-06-01_16-00_topic", nil
	}

	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"import", srcFile, "--stereo-split", "--name=topic"}, &out, &errOut, deps)
	if code != 0 {
		t.Fatalf("import failed: code=%d stderr=%q", code, errOut.String())
	}
	if captured.DeleteSrc {
		t.Fatal("cmdImport MUST set DeleteSrc=false so original user files are never deleted (M8)")
	}
	if !captured.StereoSplit || captured.CustomName != "topic" || captured.AudioPath != srcFile ||
		captured.AppName != "import-user-recording.opus" || !captured.StartedAt.Equal(fixedNow) {
		t.Fatalf("unexpected pipeline.Job wired by cmdImport: %+v", captured)
	}
	if _, err := os.Stat(srcFile); err != nil {
		t.Fatalf("original user file must remain untouched: %v", err)
	}
}

func TestCmdSummarize_ValidationAndWiring(t *testing.T) {
	isolateXDG(t)

	deps := defaultCLIDeps()
	var gotFolder string
	deps.summarizeFolder = func(_ context.Context, _ *config.Config, folder string) error {
		gotFolder = folder
		return nil
	}

	// Missing folder argument fails with exit 1
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"summarize"}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "specify the session folder") {
		t.Fatalf("expected missing folder error, code=%d stderr=%q", code, errOut.String())
	}

	// Valid folder passes absolute path to summarizeFolder
	target := t.TempDir()
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"summarize", target}, &out, &errOut, deps); code != 0 {
		t.Fatalf("summarize failed: code=%d stderr=%q", code, errOut.String())
	}
	if gotFolder != target || !strings.Contains(out.String(), target) {
		t.Fatalf("gotFolder=%q stdout=%q want %q", gotFolder, out.String(), target)
	}

	// Downstream error propagates as exit code 1
	deps.summarizeFolder = func(context.Context, *config.Config, string) error {
		return errors.New("no transcript.md found")
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"summarize", target}, &out, &errOut, deps); code != 1 || !strings.Contains(errOut.String(), "no transcript.md found") {
		t.Fatalf("expected propagated error exit 1, code=%d stderr=%q", code, errOut.String())
	}
}

// TestHelperMain invokes the real main() in a child process to verify true os.Args / os.Exit wiring.
func TestHelperMain(t *testing.T) {
	if os.Getenv("GO_WANT_MAIN_HELPER") != "1" {
		return
	}
	// Replace os.Args so main() sees the requested subcommand arguments after "--".
	idx := -1
	for i, a := range os.Args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx == -1 {
		os.Exit(2)
	}
	os.Args = append([]string{"acta"}, os.Args[idx+1:]...)
	main()
}

func TestMain_RealProcessExitCodes(t *testing.T) {
	t.Parallel()

	// Exit 0 on version
	cmdOK := exec.Command(os.Args[0], "-test.run=^TestHelperMain$", "--", "version")
	cmdOK.Env = append(os.Environ(), "GO_WANT_MAIN_HELPER=1")
	out, err := cmdOK.CombinedOutput()
	if err != nil {
		t.Fatalf("real main(version) failed: %v (output=%q)", err, string(out))
	}
	if !strings.Contains(string(out), "acta v"+version) {
		t.Fatalf("real main(version) output = %q", string(out))
	}

	// Exit 1 on unknown subcommand
	cmdBad := exec.Command(os.Args[0], "-test.run=^TestHelperMain$", "--", "not-a-command")
	cmdBad.Env = append(os.Environ(), "GO_WANT_MAIN_HELPER=1")
	outBad, errBad := cmdBad.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(errBad, &exitErr) || exitErr.ExitCode() != 1 {
		t.Fatalf("real main(not-a-command) want exit code 1, got err=%v output=%q", errBad, string(outBad))
	}
	if !strings.Contains(string(outBad), "Unknown subcommand: not-a-command") {
		t.Fatalf("unexpected stderr/stdout: %q", string(outBad))
	}
}

func FuzzParseImportArgs(f *testing.F) {
	f.Add("file.opus", "--stereo-split", "--name=sprint")
	f.Add("--name=", "file.opus", "")
	f.Add("--", "-weird.opus", "--name")
	f.Add("-x", "--name", "   ")

	f.Fuzz(func(t *testing.T, a1, a2, a3 string) {
		var args []string
		for _, a := range []string{a1, a2, a3} {
			if a != "" {
				args = append(args, a)
			}
		}
		file, _, _, err := parseImportArgs(args)
		if err == nil && file == "" {
			t.Fatalf("invariant violated: nil error with empty file for args=%q", args)
		}
	})
}
