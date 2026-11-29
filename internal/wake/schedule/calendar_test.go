package schedule

import (
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestNext(t *testing.T) {
	Convey("Impossible calendar dates fail, but Feb 29 survives non-leap centuries", t, func() {
		now := time.Date(2096, 3, 1, 0, 0, 0, 0, time.UTC)
		_, err := Next(time.Time{}, "0 0 31 2 *", "UTC", now)
		So(err, ShouldNotBeNil)
		next, err := Next(time.Time{}, "0 0 29 2 *", "UTC", now)
		So(err, ShouldBeNil)
		So(next.Format(time.RFC3339), ShouldEqual, "2104-02-29T00:00:00Z")
	})
}
