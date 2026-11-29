// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"fmt"
	"time"
)

// Speed estimates a transfer's rate: an exponentially weighted mean of
// the rates over windows of at least speedWindow, so a burst of chunks
// does not swing it.
type Speed struct {
	at   time.Time
	done int64
	rate float64
	ok   bool
}

const (
	speedWindow = time.Second
	speedAlpha  = 0.4 // weight of the newest window
)

// Add records that done bytes had moved at now.
func (s *Speed) Add(now time.Time, done int64) {
	if s.at.IsZero() {
		s.at, s.done = now, done
		return
	}
	dt := now.Sub(s.at)
	if dt < speedWindow {
		return
	}
	r := float64(done-s.done) / dt.Seconds()
	if !s.ok {
		s.rate, s.ok = r, true
	} else {
		s.rate = speedAlpha*r + (1-speedAlpha)*s.rate
	}
	s.at, s.done = now, done
}

// Rate is the estimate in bytes a second, 0 before the first window.
func (s *Speed) Rate() float64 { return max(s.rate, 0) }

// Left is how long remaining bytes take at the estimate.
func (s *Speed) Left(remaining int64) (time.Duration, bool) {
	if !s.ok || s.rate <= 0 || remaining < 0 {
		return 0, false
	}
	return time.Duration(float64(remaining) / s.rate * float64(time.Second)).Round(time.Second), true
}

// Reset forgets the estimate, as when a transfer resumes.
func (s *Speed) Reset() { *s = Speed{} }

// FormatLeft says d as m:ss or h:mm:ss.
func FormatLeft(d time.Duration) string {
	sec := int64(d.Round(time.Second) / time.Second)
	if sec < 3600 {
		return fmt.Sprintf("%d:%02d", sec/60, sec%60)
	}
	return fmt.Sprintf("%d:%02d:%02d", sec/3600, sec/60%60, sec%60)
}
