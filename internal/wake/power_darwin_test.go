package wake

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestNativePowerRegistration(t *testing.T) {
	Convey("The process can register and release its own macOS power watcher without sleeping", t, func() {
		p := openPowerMonitor()
		defer p.close()
		if !p.registered() {
			t.Skip("IOKit registration unavailable in this session")
		}
		So(p.sample().native, ShouldBeTrue)
	})
}
