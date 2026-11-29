package sleep

import (
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Monitor detects completed Linux suspends using the clock gap and kernel counter.
type Monitor struct {
	suspendCount uint64        // Last observed successful suspend count.
	countKnown   bool          // Whether a suspend count has been recorded.
	countGap     time.Duration // Clock gap at the last counter observation.
	generation   uint64        // Synthetic wake sequence used by the tracker.
}

func Open() Monitor              { return Monitor{} }
func (Monitor) Registered() bool { return false }
func (Monitor) Close()           {}

func (p *Monitor) Sample() Sample {
	for range 4 {
		var before, boot, after unix.Timespec
		if unix.ClockGettime(unix.CLOCK_MONOTONIC, &before) != nil ||
			unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot) != nil ||
			unix.ClockGettime(unix.CLOCK_MONOTONIC, &after) != nil {
			break
		}
		// BOOTTIME includes suspend. Bracket it with MONOTONIC to bound sampling error.
		if span := time.Duration(after.Nano() - before.Nano()); span >= 0 && span < time.Millisecond {
			gap := time.Duration(boot.Nano() - after.Nano())
			return Sample{Gap: gap, Generation: p.sampleSuspendCount(gap)}
		}
	}
	return Sample{Gap: math.MinInt64}
}

func (p *Monitor) sampleSuspendCount(gap time.Duration) uint64 {
	raw, err := os.ReadFile("/sys/power/suspend_stats/success")
	if err != nil {
		return p.generation
	}
	count, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return p.generation
	}
	if p.countKnown && count > p.suspendCount && gap-p.countGap <= minimumSleepGap {
		// Some s2idle paths keep both clocks advancing. Avoid counting a clock-detected wake twice.
		p.generation += 2
	}
	if !p.countKnown || count != p.suspendCount {
		p.suspendCount, p.countGap, p.countKnown = count, gap, true
	}
	return p.generation
}
