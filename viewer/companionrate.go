// SPDX-License-Identifier: GPL-2.0-or-later

package viewer

import "time"

// Adaptive video bitrate for a Mac Companion session. Over TCP a link that is
// too slow shows as delay, never as loss: pictures wait in the Mac's buffers.
// Over UDP a router with short queues drops datagrams instead. The client sees
// both, picks the target and reports it in Feedback.TargetBitrateKbps, which
// every host version follows.
const (
	compRateStart  = 12000 // kbit/s, what a host starts at
	compRateFast   = 24000 // start at most here: a short train flatters Wi-Fi
	compRateMin    = 500   // the host's floor
	compRateMax    = 40000 // the host's ceiling
	compRateEvery  = 500 * time.Millisecond
	compRateIdle   = time.Second            // a longer gap between pictures starts a new window
	compRateHigh   = 80 * time.Millisecond  // standing delay that means congestion
	compRateLow    = 30 * time.Millisecond  // standing delay that allows an increase
	compRateSteady = 10 * time.Millisecond  // smallest change that a growing queue shows
	compRateQuiet  = 2 * time.Second        // without congestion before an increase
	compRateFrames = 3                      // pictures that make a window conclusive
	compRateStuck  = 4                      // cuts without effect before the path itself counts as slower
	compRateDrain  = 20 * time.Millisecond  // a queue this much shorter than a window ago is draining
	compRateBase   = 30 * time.Second       // half the life of the delay baseline
	compRateLossy  = 80                     // per mille lost that means congestion; Wi-Fi loses less
	compRateHeavy  = 150                    // per mille lost that is never taken as usual
	compRateClean  = 20                     // per mille lost that allows an increase
	compRateBusy   = 200 * time.Millisecond // of work that tells what the link carries
	compRateProof  = 10 * time.Second       // without congestion before a try past the measured speed
	compRateTries  = 5                      // failed tries that make that wait longer
)

// companionRate turns the arrival of pictures into a target bitrate. One
// goroutine.
type companionRate struct {
	target, max int // kbit/s
	link        int // measured before the first picture, 0 if not
	// Lowest delay in this and the previous compRateBase, each valid when its
	// flag is set. The clocks of the two computers differ, so a delay only
	// means something relative to them.
	base, prevBase       time.Duration
	haveBase, havePrev   bool
	baseAt               time.Time
	winAt, lastAt        time.Time // window start, last picture
	bytes, frames        int
	busy                 time.Duration // time the link took to send bytes
	low                  time.Duration // lowest delay in the window
	congested, stuckCuts int           // congested windows and cuts in a row
	lastStanding         time.Duration
	lastCut, quietFrom   time.Time // last cut, last sign of congestion
	began                time.Time // first picture
	loss                 int       // datagrams lost in the window, per mille
	cutLoss              int       // loss that led to the last cut for loss, 0 if none did
	usual                int       // loss that sending less does not change
	peak                 int       // target before the last run of cuts
	tries                int       // tries past the link's measured speed that ended in a cut
}

func newCompanionRate(maxKbps int) *companionRate {
	limit := compRateMax
	if maxKbps > 0 {
		limit = min(max(maxKbps, compRateMin), limit)
	}
	return &companionRate{target: min(compRateStart, limit), max: limit}
}

// measured starts from the link's speed, unless pictures have shown more already.
func (r *companionRate) measured(kbps int) {
	r.link = kbps
	if r.lastCut.IsZero() {
		r.target = max(min(kbps*7/10, compRateFast, r.max), compRateMin)
	}
}

// due reports whether a picture at now ends the window.
func (r *companionRate) due(now time.Time) bool {
	return !r.lastAt.IsZero() && now.Sub(r.winAt) >= compRateEvery
}

// observe records a picture of n bytes captured at pts, on the Mac's clock,
// and received at now. At the end of a window it returns true, and target is
// up to date.
func (r *companionRate) observe(now time.Time, pts time.Duration, n int) bool {
	delay := time.Duration(now.UnixNano()) - pts
	gap := now.Sub(r.lastAt)
	r.rebase(now, delay)
	queued := delay - r.baseline()
	// After a gap, a late picture was long on the way; any other comes from a
	// screen that was still.
	if r.began.IsZero() {
		r.began = now
	}
	if r.lastAt.IsZero() || gap > compRateIdle && queued < compRateHigh {
		r.winAt, r.bytes, r.frames, r.busy = now, 0, 0, 0
		gap = 0
	}
	r.lastAt = now
	r.busy += min(gap, queued)
	if r.frames == 0 || delay < r.low {
		r.low = delay
	}
	r.bytes += n
	r.frames++
	dt := now.Sub(r.winAt)
	if dt < compRateEvery {
		return false
	}
	r.step(now, dt)
	r.winAt, r.bytes, r.frames, r.busy = now, 0, 0, 0
	return true
}

// rebase keeps the lowest delay of the last one to two compRateBase.
func (r *companionRate) rebase(now time.Time, delay time.Duration) {
	if r.haveBase && now.Sub(r.baseAt) >= compRateBase {
		r.prevBase, r.havePrev = r.base, true
		r.haveBase = false
	}
	if !r.haveBase {
		r.base, r.haveBase, r.baseAt = delay, true, now
	}
	r.base = min(r.base, delay)
}

func (r *companionRate) baseline() time.Duration {
	if r.havePrev {
		return min(r.base, r.prevBase)
	}
	return r.base
}

// step ends a window of dt. The lowest delay in it tells a standing queue from
// the short one behind a large picture.
func (r *companionRate) step(now time.Time, dt time.Duration) {
	standing := r.low - r.baseline()
	change := standing - r.lastStanding
	r.lastStanding = standing
	delivered := int(float64(r.bytes) * 8 / 1000 / dt.Seconds())
	before := r.target
	// What arrived while the link was busy is what it carries. Far below that, a
	// cut does not empty the queue sooner, and the encoder skips pictures.
	carries := int(float64(r.bytes) * 8 / 1000 / max(r.busy, time.Millisecond).Seconds())
	floor := compRateMin
	if r.busy >= compRateBusy {
		floor = max(floor, min(before, carries*6/10))
	}
	if r.loss*2 < r.usual {
		r.usual = 0
	}
	if r.loss >= max(compRateLossy, r.usual*2) && standing < compRateHigh {
		if now.Sub(r.lastCut) >= 2*compRateEvery { // the last cut shows by then
			if r.cutLoss > 0 && r.loss <= compRateHeavy && r.loss*3 >= r.cutLoss*2 && standing < compRateLow {
				// Sending less did not help, and no queue grows: the way loses
				// that much of anything.
				r.usual, r.cutLoss = r.loss, 0
				r.target, r.lastCut = max(r.peak*85/100, r.target), now
				return
			}
			r.cutLoss = r.loss
			r.cutting(now)
			r.target = max(min(r.target, max(delivered, r.target/2))*85/100, floor)
			r.lastCut = now
		}
		r.quietFrom = now
		return
	}
	// The link carries more than the target: a large picture caused the delay,
	// which the host sends at a pace not far above the target. The queue empties
	// without a cut, and lower targets would make such delays longer.
	roomy := r.busy >= compRateBusy && carries*5 > r.target*6
	switch {
	case standing >= compRateHigh && !roomy:
		r.congested++
		if r.frames < compRateFrames && r.congested < 2 {
			return // one late picture proves nothing
		}
		if !r.lastCut.IsZero() && now.Add(-standing).Before(r.lastCut) {
			return // captured before the last cut, which cannot show yet
		}
		switch {
		case r.stuckCuts > 0 && change <= -compRateDrain:
			r.stuckCuts = 1
			r.quietFrom = now
			return // the last cut was enough
		case change >= compRateDrain:
			r.stuckCuts = 1 // the queue grows: it is this stream's
		default:
			r.stuckCuts++
		}
		if r.stuckCuts > compRateStuck {
			// Sending less did not shorten the delay: it is the path's, as
			// after a change of network, and not this stream's queue.
			r.base, r.haveBase, r.baseAt, r.havePrev = r.low, true, now, false
			r.stuckCuts = 0
			return
		}
		// Go below what it carries, by more for a longer queue, to drain it in about two
		// seconds.
		keep := 100 - min(max(int(standing*100/(2*time.Second)), 15), 50)
		r.cutting(now)
		r.target = max(min(r.target, carries)*keep/100, r.target/4, floor)
		r.lastCut, r.quietFrom = now, now
	case standing > compRateLow && !roomy && (change >= compRateSteady || change <= -compRateSteady):
		r.congested = 0
	default:
		r.congested, r.stuckCuts = 0, 0
		// A steady delay under compRateHigh is the encoder's: a queue would grow.
		// Increase only on demand: a still screen says nothing about the link.
		if now.Sub(r.quietFrom) >= compRateQuiet && r.loss <= max(compRateClean, r.usual*3/2) && delivered*10 >= r.target*7 {
			r.cutLoss = 0
			if r.lastCut.IsZero() {
				r.target = min(r.target*108/100+100, r.max)
			} else if r.target < r.peak/2 { // far from it: the link may have recovered
				r.target = min(r.target*115/100+25, r.max)
			} else { // the limit is known to be near: approach it slowly
				r.target = min(r.target*104/100+25, r.max)
			}
			if roomy {
				r.target = max(min(r.target, carries*5/6), before)
			}
			if r.link > 0 {
				// The queue shows an excess only once a large picture comes, and
				// then all at once. Go past the measured speed with proof only, and
				// seldom: a link that is full loses the pictures that follow.
				most := r.link * 9 / 10
				if min(now.Sub(r.quietFrom), now.Sub(r.began)) >= compRateProof<<r.tries {
					most = max(most, delivered*108/100)
				}
				r.target = max(min(r.target, most), before)
			}
		}
	}
}

// cutting notes the target before a run of cuts.
func (r *companionRate) cutting(now time.Time) {
	if now.Sub(r.lastCut) > 5*time.Second {
		r.peak = r.target
		if r.link > 0 && r.target > r.link*9/10 {
			r.tries = min(r.tries+1, compRateTries)
		}
	}
}
