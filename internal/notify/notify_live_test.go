// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>
//go:build integration

package notify

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

// TestLiveNotifySend_RealArgvContract invokes the installed notify-send binary
// with the production argument vector through the real Notifier path. It ensures
// notify-send still accepts our flags and that a leading-dash body is protected
// by the `--` separator instead of being parsed as an option.
func TestLiveNotifySend_RealArgvContract(t *testing.T) {
	if _, err := exec.LookPath("notify-send"); err != nil {
		t.Fatalf("live integration test requires notify-send in PATH: %v", err)
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" &&
		os.Getenv("DISPLAY") == "" &&
		os.Getenv("WAYLAND_DISPLAY") == "" {
		t.Skip("no desktop/DBus session available for real notify-send contract test")
	}

	n := New(true)
	var gotPath string
	var gotArgs []string
	var runErr error
	var stderr bytes.Buffer
	n.runner = func(path string, args ...string) error {
		gotPath = path
		gotArgs = append([]string(nil), args...)
		cmd := exec.Command(path, args...)
		cmd.Stderr = &stderr
		runErr = cmd.Run()
		return runErr
	}

	n.Warn("live-contract", "Acta live contract test", "--payload-is-not-an-option", 0)

	if runErr != nil {
		t.Fatalf("real notify-send rejected production argv: %v\npath=%s\nargs=%v\nstderr=%s",
			runErr, gotPath, gotArgs, stderr.String())
	}
	if gotPath == "" || len(gotArgs) == 0 || gotArgs[len(gotArgs)-1] != "--payload-is-not-an-option" {
		t.Fatalf("unexpected real notify-send invocation: path=%q args=%v", gotPath, gotArgs)
	}
}
