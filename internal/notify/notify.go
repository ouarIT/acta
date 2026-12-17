// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package notify

import (
	"os/exec"
	"sync"
	"time"
)

// Notifier sends rate-limited desktop notifications via notify-send.
type Notifier struct {
	enabled  bool
	now      func() time.Time
	lookPath func(string) (string, error)
	runner   func(path string, args ...string) error

	mu       sync.Mutex
	lastSent map[string]time.Time
}

func New(enabled bool) *Notifier {
	return &Notifier{
		enabled:  enabled,
		now:      time.Now,
		lookPath: exec.LookPath,
		runner:   defaultRunner,
		lastSent: make(map[string]time.Time),
	}
}

func defaultRunner(path string, args ...string) error {
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

// Send dispatches a notification unless the same key was sent within cooldown.
func (n *Notifier) Send(key, urgency, icon, title, body string, cooldown time.Duration) {
	if !n.enabled {
		return
	}
	if key != "" && cooldown > 0 {
		now := n.now()
		n.mu.Lock()
		if prev, ok := n.lastSent[key]; ok && now.Sub(prev) < cooldown {
			n.mu.Unlock()
			return
		}
		n.lastSent[key] = now
		n.mu.Unlock()
	}

	path, err := n.lookPath("notify-send")
	if err != nil {
		return
	}
	args := []string{
		"--app-name=Acta",
		"--urgency=" + urgency,
	}
	if icon != "" {
		args = append(args, "--icon="+icon)
	}
	args = append(args, "--", title, body)
	_ = n.runner(path, args...)
}

func (n *Notifier) Info(key, title, body string, cooldown time.Duration) {
	n.Send(key, "normal", "audio-input-microphone", title, body, cooldown)
}

func (n *Notifier) Warn(key, title, body string, cooldown time.Duration) {
	n.Send(key, "critical", "dialog-warning", title, body, cooldown)
}

func (n *Notifier) Done(title, body string) {
	n.Send("", "normal", "document-save", title, body, 0)
}
