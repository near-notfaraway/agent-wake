//go:build !linux && (!darwin || !cgo)

package sleep

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSleepOther(t *testing.T) {
	Convey("The fallback power monitor reports no native registration or sample", t, func() {
		monitor := Open()
		So(monitor.Registered(), ShouldBeFalse)
		So(monitor.Sample(), ShouldResemble, Sample{})
		monitor.Close()
		monitor.Close()
	})
}
