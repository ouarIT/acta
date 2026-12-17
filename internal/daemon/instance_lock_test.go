// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package daemon

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ouarIT/acta/internal/config"
)

func TestInstanceLock_SingleInstance(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	lock1, err := acquireInstanceLock()
	if err != nil {
		t.Fatalf("first acquireInstanceLock failed: %v", err)
	}
	if _, err := os.Stat(config.LockPath()); err != nil {
		t.Fatalf("lock file was not created at %s: %v", config.LockPath(), err)
	}

	if second, err := acquireInstanceLock(); err == nil {
		_ = second.Close()
		t.Fatal("second acquireInstanceLock must fail while the first daemon holds the lock")
	} else if !strings.Contains(err.Error(), "already running") {
		t.Fatalf("unexpected second-lock error: %v", err)
	}

	if err := lock1.Close(); err != nil {
		t.Fatalf("close first lock: %v", err)
	}
	lock2, err := acquireInstanceLock()
	if err != nil {
		t.Fatalf("lock must be reusable after close/release: %v", err)
	}
	if err := lock2.Close(); err != nil {
		t.Fatalf("close second lock: %v", err)
	}
}

func TestDaemonRun_RejectsSecondInstanceAndKeepsLiveSocket(t *testing.T) {
	shortRuntimeDir(t)

	h1 := newTestDaemon(t)
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	runErr1 := make(chan error, 1)
	go func() { runErr1 <- h1.daemon.Run(ctx1) }()

	sockPath := config.SocketPath()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("first daemon did not create socket %s: %v", sockPath, err)
	}

	h2 := newTestDaemon(t)
	err := h2.daemon.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second daemon Run must fail with already-running error, got: %v", err)
	}

	// The rejected instance must not have unlinked or replaced the first daemon's socket.
	resp, ipcErr := SendIPC(IPCRequest{Action: "status"})
	if ipcErr != nil || !resp.OK {
		t.Fatalf("first daemon IPC must remain reachable after second instance rejection: resp=%+v err=%v", resp, ipcErr)
	}

	cancel1()
	select {
	case err := <-runErr1:
		if err != nil {
			t.Fatalf("first daemon shutdown returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("first daemon did not stop after cancellation")
	}
}
