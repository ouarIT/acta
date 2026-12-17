// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright (C) 2026 Orlando Aguilar <orlando.aguilar@ouarit.com>

package signal

import (
	"encoding/binary"
	"math"
	"sync"
	"testing"
)

func makeStereoPCM(seconds, sampleRate int, ampL, ampR float64) []byte {
	totalFrames := seconds * sampleRate
	buf := make([]byte, totalFrames*4)
	for i := 0; i < totalFrames; i++ {
		s := math.Sin(2 * math.Pi * 440 * float64(i) / float64(sampleRate))
		l := int16(ampL * s * 32767.0)
		r := int16(ampR * s * 32767.0)
		binary.LittleEndian.PutUint16(buf[i*4:i*4+2], uint16(l))
		binary.LittleEndian.PutUint16(buf[i*4+2:i*4+4], uint16(r))
	}
	return buf
}

func TestSignalRules(t *testing.T) {
	var mu sync.Mutex
	var alerts []AlertKind

	done := make(chan AlertKind, 10)
	a := NewAnalyzer(Thresholds{
		SampleRate:         16000,
		WindowSec:          2,
		MicZeroAlertSec:    4,
		RemoteZeroAlertSec: 6,
		AsymmetryAlertSec:  6,
		DeadAirStopSec:     8,
		VoiceThresholdDBFS: -48.0,
		DigitalZeroDBFS:    -85.0,
	}, func(al Alert) {
		mu.Lock()
		alerts = append(alerts, al.Kind)
		mu.Unlock()
		done <- al.Kind
	})

	a.FeedPCM(makeStereoPCM(6, 16000, 0.0, 0.2), false)
	seen := map[AlertKind]bool{}
	for len(seen) < 2 {
		seen[<-done] = true
	}
	if !seen[AlertMicDead] {
		t.Fatalf("expected AlertMicDead, got %v", seen)
	}
	if !seen[AlertAsymmetry] {
		t.Fatalf("expected AlertAsymmetry, got %v", seen)
	}

	a.FeedPCM(makeStereoPCM(8, 16000, 0.0, 0.0), false)
	if got := <-done; got != AlertDeadAirTimeout {
		t.Fatalf("expected AlertDeadAirTimeout, got %s", got)
	}

	done2 := make(chan AlertKind, 5)
	a2 := NewAnalyzer(Thresholds{
		SampleRate:         16000,
		WindowSec:          2,
		MicZeroAlertSec:    10,
		RemoteZeroAlertSec: 6,
		AsymmetryAlertSec:  20,
		DeadAirStopSec:     30,
		VoiceThresholdDBFS: -48.0,
		DigitalZeroDBFS:    -85.0,
	}, func(al Alert) {
		done2 <- al.Kind
	})
	a2.FeedPCM(makeStereoPCM(6, 16000, 0.2, 0.0), false)
	if got2 := <-done2; got2 != AlertRemoteSilentAtStart {
		t.Fatalf("expected AlertRemoteSilentAtStart, got %s", got2)
	}
}
