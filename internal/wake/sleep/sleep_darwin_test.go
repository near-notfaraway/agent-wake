//go:build darwin && cgo

package sleep

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestOpen(t *testing.T) {
	Convey("The process can register and release its own macOS power watcher without sleeping", t, func() {
		p := Open()
		defer p.Close()
		if !p.Registered() {
			t.Skip("IOKit registration unavailable in this session")
		}
		So(p.Sample().Native, ShouldBeTrue)
	})
}
