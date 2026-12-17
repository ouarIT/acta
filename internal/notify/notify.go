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
	mu       sync.Mutex
	lastSent map[string]time.Time
}

func New(enabled bool) *Notifier {
	return &Notifier{
		enabled:  enabled,
		lastSent: make(map[string]time.Time),
	}
}

// Send dispatches a notification unless the same key was sent within cooldown.
func (n *Notifier) Send(key, urgency, icon, title, body string, cooldown time.Duration) {
	if !n.enabled {
		return
	}
	if key != "" && cooldown > 0 {
		n.mu.Lock()
		if prev, ok := n.lastSent[key]; ok && time.Since(prev) < cooldown {
			n.mu.Unlock()
			return
		}
		n.lastSent[key] = time.Now()
		n.mu.Unlock()
	}

	path, err := exec.LookPath("notify-send")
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
	args = append(args, title, body)
	cmd := exec.Command(path, args...)
	if err := cmd.Start(); err == nil {
		go func() {
			_ = cmd.Wait()
		}()
	}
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
