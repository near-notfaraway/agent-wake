package sleep

import (
	"math"
	"os"
	"slices"
	"testing"
	"time"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
	"golang.org/x/sys/unix"
)

func TestLinuxMonitorSample(t *testing.T) {
	type reading struct {
		clock int32
		at    time.Duration
		err   error
	}
	const mono, boot = unix.CLOCK_MONOTONIC, unix.CLOCK_BOOTTIME
	stable := []reading{{mono, time.Hour, nil}, {boot, time.Hour + 5*time.Second, nil}, {mono, time.Hour, nil}}
	slow := []reading{{mono, time.Hour, nil}, {boot, time.Hour + 5*time.Second, nil}, {mono, time.Hour + 2*time.Millisecond, nil}}
	invalid := time.Duration(math.MinInt64)
	for _, tc := range []struct {
		name  string
		reads []reading
		want  time.Duration
	}{
		{"reports accumulated suspension without native notifications", stable, 5 * time.Second},
		{"retries a sample spread over more than a millisecond", slices.Concat(slow, stable), 5 * time.Second},
		{"does not report a gap for repeated unstable reads", slices.Concat(slow, slow, slow, slow), invalid},
		{"reports an unavailable monotonic clock", []reading{{mono, 0, unix.EINVAL}}, invalid},
		{"reports an unavailable boot clock", []reading{stable[0], {boot, 0, unix.EINVAL}}, invalid},
		{"discards a failed final clock read", []reading{stable[0], stable[1], {mono, 0, unix.EINVAL}}, invalid},
	} {
		PatchConvey(tc.name, t, func() {
			count := 0
			clocks := make([]int32, len(tc.reads))
			warmup := &unix.Timespec{}
			Mock(unix.ClockGettime).To(func(clock int32, ts *unix.Timespec) error {
				if ts == warmup {
					return nil
				}
				if count >= len(tc.reads) {
					count++
					return unix.EINVAL
				}
				read := tc.reads[count]
				clocks[count] = clock
				count++
				*ts = unix.NsecToTimespec(int64(read.at))
				return read.err
			}).Build()
			// Prime the reflective hook before Sample passes non-escaping stack pointers.
			So(unix.ClockGettime(mono, warmup), ShouldBeNil)
			monitor := Open()
			defer monitor.Close()
			So(monitor.Registered(), ShouldBeFalse)
			So(monitor.Sample(), ShouldResemble, Sample{Gap: tc.want})
			So(count, ShouldEqual, len(tc.reads))
			for i, read := range tc.reads {
				So(clocks[i], ShouldEqual, read.clock)
			}
		})
	}
	PatchConvey("An s2idle resume can advance the suspend counter without increasing the clock gap", t, func() {
		counter := "7\n"
		var clockGap time.Duration
		Mock(os.ReadFile).To(func(path string) ([]byte, error) {
			So(path, ShouldEqual, "/sys/power/suspend_stats/success")
			if counter == "" {
				return nil, os.ErrNotExist
			}
			return []byte(counter), nil
		}).Build()
		Mock(unix.ClockGettime).To(func(clock int32, ts *unix.Timespec) error {
			*ts = unix.NsecToTimespec(int64(time.Hour))
			if clock == boot {
				*ts = unix.NsecToTimespec(int64(time.Hour + clockGap))
			}
			return nil
		}).Build()
		monitor := Open()
		defer monitor.Close()
		tracker := NewTracker(monitor.Sample())
		now := time.Now()
		tick := func() time.Time {
			_, ready, wokeAt := tracker.SampleTick(monitor.Sample, func() time.Time { return now })
			So(ready, ShouldBeTrue)
			return wokeAt
		}
		So(tick().IsZero(), ShouldBeTrue)
		counter = ""
		So(tick().IsZero(), ShouldBeTrue)
		counter = "8\n"
		So(tick().Equal(now), ShouldBeTrue)
		So(tick().IsZero(), ShouldBeTrue)
		clockGap = time.Second
		So(tick().Equal(now), ShouldBeTrue)
		counter = "9\n"
		So(tick().IsZero(), ShouldBeTrue)
	})
}
