package wake

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSchedulePower(t *testing.T) {
	Convey("A resumed timer cannot register schedules before wake completion", t, func() {
		sleep := &schedulePower{}
		ready, slept := sleep.advance(powerSample{generation: 1, native: true})
		So(ready, ShouldBeFalse)
		ready, slept = sleep.advance(powerSample{gap: time.Hour, generation: 1, native: true})
		So(ready, ShouldBeFalse)
		ready, slept = sleep.advance(powerSample{gap: time.Hour, generation: 2, native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeTrue)
		ready, slept = sleep.advance(powerSample{gap: time.Hour, generation: 2, native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeFalse)
	})
	Convey("The native clock guard also holds a resumed timer before callback delivery", t, func() {
		sleep := &schedulePower{}
		ready, _ := sleep.advance(powerSample{gap: time.Hour, native: true})
		So(ready, ShouldBeFalse)
		ready, _ = sleep.advance(powerSample{gap: time.Hour, native: true})
		So(ready, ShouldBeFalse)
		ready, slept := sleep.advance(powerSample{gap: time.Hour, generation: 2, native: true})
		So(ready, ShouldBeTrue)
		So(slept, ShouldBeTrue)
	})
	Convey("Without native registration, a clock gap is treated as a missed interval", t, func() {
		sleep := &schedulePower{}
		now := time.Date(2026, 11, 26, 2, 1, 0, 0, time.UTC)
		_, ready, missedThrough := sleep.sampleTick(func() powerSample { return powerSample{gap: time.Hour} },
			func() time.Time { return now })
		So(ready, ShouldBeTrue)
		So(missedThrough.Equal(now), ShouldBeTrue)
	})
	Convey("A pre-sleep wall time cannot consume a post-wake transition", t, func() {
		pre := time.Date(2026, 11, 26, 1, 1, 0, 0, time.UTC)
		post := pre.Add(time.Hour)
		before := powerSample{native: true}
		woke := post.Add(-time.Millisecond)
		after := powerSample{native: true, gap: time.Hour, generation: 2, wokeAt: woke}
		sleep := &schedulePower{last: before}
		sample := func() powerSample { return before }
		_, ready, _ := sleep.sampleTick(sample, func() time.Time {
			before = after // Resume after sampling the old wall time.
			return pre
		})
		So(ready, ShouldBeFalse)
		got, ready, missedThrough := sleep.sampleTick(sample, func() time.Time { return post })
		So(ready, ShouldBeTrue)
		So(missedThrough.Equal(woke), ShouldBeTrue)
		So(got.Equal(post), ShouldBeTrue)
	})
}
