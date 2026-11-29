package sleep

import (
	"math"
	"time"
)

// Sample describes the sleep signals observed at one instant.
type Sample struct {
	Gap        time.Duration // Estimated total sleep time; math.MinInt64 marks an invalid sample.
	Generation uint64        // Odd while sleeping; even initially or after wake completes.
	Native     bool          // Whether native power notifications are registered.
	WokeAt     time.Time     // Wall time of the latest wake notification, if observed.
}

const minimumSleepGap = 20 * time.Millisecond

// Tracker tracks sleep transitions independently of schedule storage.
// Callers may copy it to stage a transition and commit the copy after persisting their work.
type Tracker struct {
	last         Sample // Most recent stable sample.
	pending      bool   // Whether sleep still needs to be reported to the caller.
	awaitingWake bool   // Whether a native wake notification is still expected.
}

// NewTracker starts tracking from the current power sample.
func NewTracker(initial Sample) Tracker {
	return Tracker{last: initial}
}

// SampleTick returns a stable wall time, readiness, and a wake boundary on the first ready tick after sleep.
// The boundary uses the wake notification time, or now when only a clock gap is available; otherwise it is zero.
func (p *Tracker) SampleTick(sample func() Sample, wallNow func() time.Time) (now time.Time, ready bool, wokeAt time.Time) {
	before := sample()
	now = wallNow()
	after := sample()
	if before.Gap == math.MinInt64 || after.Gap == math.MinInt64 ||
		before.Generation != after.Generation || after.Gap-before.Gap > minimumSleepGap {
		return now, false, time.Time{}
	}
	ready, slept := p.advance(after)
	if slept {
		wokeAt = now // The clock-gap fallback has no precise wall boundary.
		if !after.WokeAt.IsZero() && after.WokeAt.Before(now) {
			wokeAt = after.WokeAt
		}
	}
	return now, ready, wokeAt
}

// advance consumes a stable sample and reports each completed sleep once.
func (p *Tracker) advance(sample Sample) (ready, slept bool) {
	if sample.Gap == math.MinInt64 {
		return false, false
	}
	// A resumed timer can run before IOKit posts SystemHasPoweredOn.
	changed := sample.Generation != p.last.Generation
	gap := p.last.Gap != math.MinInt64 && sample.Gap-p.last.Gap > minimumSleepGap
	if changed || gap {
		p.pending = true
	}
	if sample.Native && gap && !changed && sample.Generation%2 == 0 {
		p.awaitingWake = true
	}
	if changed && sample.Generation%2 == 0 {
		p.awaitingWake = false
	}
	p.last = sample
	if sample.Generation%2 != 0 || p.awaitingWake {
		return false, false
	}
	if p.pending {
		p.pending = false
		return true, true
	}
	return true, false
}
