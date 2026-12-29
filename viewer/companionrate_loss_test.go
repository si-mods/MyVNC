// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import (
	"testing"
	"time"
)

func TestCompanionRateFollowsLoss(t *testing.T) {
	r := newCompanionRate(0)
	now := time.Unix(1000, 0)
	run := func(d time.Duration, loss int) {
		for end := now.Add(d); now.Before(end); now = now.Add(16 * time.Millisecond) {
			r.loss = loss
			// Full use of the target, without any delay.
			r.observe(now, time.Duration(now.UnixNano()), r.target*2)
		}
	}
	run(3*time.Second, 5)
	before := r.target
	if before < compRateStart {
		t.Fatalf("a little loss lowered the bitrate to %d", before)
	}
	run(3*time.Second, 200)
	if r.target >= before*3/4 || r.target < before/8 {
		t.Fatalf("20 %% loss: %d from %d", r.target, before)
	}
	low := r.target
	run(10*time.Second, 0)
	if r.target <= low {
		t.Fatal("no increase after the loss ended")
	}
}
