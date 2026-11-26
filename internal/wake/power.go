package wake

import (
	"math"
	"time"
)

type powerSample struct {
	gap        time.Duration // Accumulated suspended time.
	generation uint64        // Odd while sleeping; even after wake completes.
	native     bool
	wokeAt     time.Time
}

type schedulePower struct {
	last         powerSample
	pending      bool
	awaitingWake bool
}

const minimumSleepGap = 20 * time.Millisecond

func (p *schedulePower) sampleTick(sample func() powerSample, wallNow func() time.Time) (now time.Time, ready bool, missedThrough time.Time) {
	before := sample()
	now = wallNow()
	after := sample()
	if before.gap == math.MinInt64 || after.gap == math.MinInt64 ||
		before.generation != after.generation || after.gap-before.gap > minimumSleepGap {
		return now, false, time.Time{}
	}
	ready, slept := p.advance(after)
	if slept {
		missedThrough = now // The clock-gap fallback has no precise wall boundary.
		if !after.wokeAt.IsZero() && after.wokeAt.Before(now) {
			missedThrough = after.wokeAt
		}
	}
	return now, ready, missedThrough
}

func (p *schedulePower) advance(sample powerSample) (ready, slept bool) {
	if sample.gap == math.MinInt64 {
		return false, false
	}
	// A resumed timer can run before IOKit posts SystemHasPoweredOn.
	changed := sample.generation != p.last.generation
	gap := p.last.gap != math.MinInt64 && sample.gap-p.last.gap > minimumSleepGap
	if changed || gap {
		p.pending = true
	}
	if sample.native && gap && !changed && sample.generation%2 == 0 {
		p.awaitingWake = true
	}
	if changed && sample.generation%2 == 0 {
		p.awaitingWake = false
	}
	p.last = sample
	if sample.generation%2 != 0 || p.awaitingWake {
		return false, false
	}
	if p.pending {
		p.pending = false
		return true, true
	}
	return true, false
}
