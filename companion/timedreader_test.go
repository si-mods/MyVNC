// SPDX-License-Identifier: GPL-2.0-or-later

package companion

import (
	"testing"
	"time"
)

func TestTimedReaderRate(t *testing.T) {
	at := time.Unix(1000, 0)
	// Bursts of TCP's slow start, one round trip apart.
	bursts := func(rtt time.Duration, kbps float64, sizes ...int) *timedReader {
		r := &timedReader{}
		now := at
		for _, size := range sizes {
			now = now.Add(rtt)
			for sent := 0; sent < size; sent += 1400 {
				now = now.Add(time.Duration(1400 * 8 / kbps * float64(time.Millisecond)))
				r.n += 1400
				r.marks = append(r.marks, timedMark{r.n, now})
			}
		}
		return r
	}
	if got := bursts(0, 1000, 95_000).rate(); got < 900 || got > 1100 {
		t.Errorf("1 Mbit/s: %d", got)
	}
	if got := bursts(200*time.Millisecond, 50_000, 14_000, 28_000, 56_000).rate(); got < 20_000 {
		t.Errorf("a fast, long way passes for a slow one: %d", got)
	}
	if got := bursts(0, 1000, 20_000).rate(); got != 0 {
		t.Errorf("a small picture: %d", got)
	}
}
