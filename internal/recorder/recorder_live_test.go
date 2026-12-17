// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>
//go:build integration

package recorder

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireLiveTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("live integration test requires %q in PATH: %v", name, err)
	}
	return path
}

// TestLiveRecorder_RealFFmpegAcceptsSegmentArgs runs the exact production FFmpeg
// argument vector (only the two PulseAudio inputs are replaced with synthetic
// lavfi sources so no microphone is touched) against the installed FFmpeg binary.
// This catches deprecated flags, filtergraph syntax changes, and missing codecs.
func TestLiveRecorder_RealFFmpegAcceptsSegmentArgs(t *testing.T) {
	ffmpeg := requireLiveTool(t, "ffmpeg")
	ffprobe := requireLiveTool(t, "ffprobe")

	dir := t.TempDir()
	segPath := filepath.Join(dir, "seg_000.opus")
	args := buildSegmentArgs("acta-live-mic", "acta-live-sink.monitor", segPath)

	replaced := 0
	for i := 0; i+3 < len(args); i++ {
		if args[i] == "-f" && args[i+1] == "pulse" && args[i+2] == "-i" {
			replaced++
			args[i+1] = "lavfi"
			if replaced == 1 {
				args[i+3] = "sine=frequency=440:duration=0.5:sample_rate=48000"
			} else {
				args[i+3] = "sine=frequency=880:duration=0.5:sample_rate=48000"
			}
			i += 3
		}
	}
	if replaced != 2 {
		t.Fatalf("expected 2 pulse input pairs in production args, replaced %d: %v", replaced, args)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("real ffmpeg rejected production recorder args: %v\nargs=%v\nstderr:\n%s", err, args, stderr.String())
	}
	if stdout.Len() == 0 {
		t.Fatal("real ffmpeg produced no stereo PCM on stdout")
	}
	if stdout.Len()%4 != 0 {
		t.Fatalf("stereo s16le PCM byte count = %d, want multiple of 4", stdout.Len())
	}
	info, err := os.Stat(segPath)
	if err != nil {
		t.Fatalf("ffmpeg did not create segment file %s: %v", segPath, err)
	}
	if info.Size() <= 512 {
		t.Fatalf("segment file too small (%d bytes) to be a valid opus recording", info.Size())
	}

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer probeCancel()
	probe := exec.CommandContext(probeCtx, ffprobe, "-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=codec_name,channels,sample_rate",
		"-of", "default=noprint_wrappers=1", segPath)
	probeOut, err := probe.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe failed on real recorder output: %v\n%s", err, probeOut)
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(probeOut), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			fields[k] = v
		}
	}
	if fields["codec_name"] != "opus" || fields["channels"] != "2" {
		t.Fatalf("unexpected recorder output metadata: %v\nraw:\n%s", fields, probeOut)
	}
}
