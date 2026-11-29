package sleep

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestTrackerAdvance(t *testing.T) {
	Convey("A resumed timer cannot register schedules before wake completion", t, func() {
		sleep := &Tracker{}
		ready, slept := sleep.advance(Sample{Generation: 1, Native: true})
		So(ready, ShouldBeFalse)
		ready, slept = sleep.advance(Sample{Gap: time.Hour, Generation: 1, Native: true})
		So(ready, ShouldBeFalse)
		ready, slept = sleep.advance(Sample{Gap: time.Hour, Generation: 2, Native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeTrue)
		ready, slept = sleep.advance(Sample{Gap: time.Hour, Generation: 2, Native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeFalse)
	})
	Convey("The native clock guard also holds a resumed timer before callback delivery", t, func() {
		sleep := &Tracker{}
		ready, _ := sleep.advance(Sample{Gap: time.Hour, Native: true})
		So(ready, ShouldBeFalse)
		ready, _ = sleep.advance(Sample{Gap: time.Hour, Native: true})
		So(ready, ShouldBeFalse)
		ready, slept := sleep.advance(Sample{Gap: time.Hour, Generation: 2, Native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeTrue)
	})
}

func TestTrackerSampleTick(t *testing.T) {
	Convey("Without native registration, a clock gap is treated as a missed interval", t, func() {
		sleep := &Tracker{}
		now := time.Date(2026, 11, 26, 2, 1, 0, 0, time.UTC)
		_, ready, wokeAt := sleep.SampleTick(func() Sample { return Sample{Gap: time.Hour} },
			func() time.Time { return now })
		So(ready, ShouldBeTrue)
		So(wokeAt.Equal(now), ShouldBeTrue)
	})
	Convey("A pre-sleep wall time cannot consume a post-wake transition", t, func() {
		pre := time.Date(2026, 11, 26, 1, 1, 0, 0, time.UTC)
		post := pre.Add(time.Hour)
		before := Sample{Native: true}
		woke := post.Add(-time.Millisecond)
		after := Sample{Native: true, Gap: time.Hour, Generation: 2, WokeAt: woke}
		sleep := NewTracker(before)
		sample := func() Sample { return before }
		_, ready, _ := sleep.SampleTick(sample, func() time.Time {
			before = after // Resume after sampling the old wall time.
			return pre
		})
		So(ready, ShouldBeFalse)
		got, ready, wokeAt := sleep.SampleTick(sample, func() time.Time { return post })
		So(ready, ShouldBeTrue)
		So(wokeAt.Equal(woke), ShouldBeTrue)
		So(got.Equal(post), ShouldBeTrue)
	})
}
