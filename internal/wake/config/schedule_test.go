package config

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestScheduleTime(t *testing.T) {
	Convey("Explicit offsets resolve DST ambiguity and invalid local dates are rejected", t, func() {
		loc, err := time.LoadLocation("America/New_York")
		So(err, ShouldBeNil)
		for _, tc := range []struct {
			input string
			want  string
		}{
			{"2026-11-27T12:00:00", "2026-11-27T17:00:00Z"},
			{"2026-11-01T01:30:00-04:00", "2026-11-01T05:30:00Z"},
			{"2026-11-01T01:30:00-05:00", "2026-11-01T06:30:00Z"},
			{"2026-01-01T00:00:00.123456789Z", "2026-01-01T00:00:00.123456789Z"},
		} {
			at, err := scheduleTime(tc.input, loc)
			So(err, ShouldBeNil)
			So(at.Format(time.RFC3339Nano), ShouldEqual, tc.want)
		}
		for _, input := range []string{
			"2026-11-01T01:30:00", "2026-03-08T02:30:00", "2026-02-30T12:00:00",
			"2026-02-30T12:00:00Z", "2026-01-01", "0000-01-01T00:00:00Z",
			"2026-01-01T00:00:00+24:00",
		} {
			_, err := scheduleTime(input, loc)
			So(err, ShouldNotBeNil)
		}
	})
}
