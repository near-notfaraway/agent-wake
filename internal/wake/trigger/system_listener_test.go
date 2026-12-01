package trigger

import (
	"context"
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestReadSystemSignals(t *testing.T) {
	Convey("The listener delivers observations in order and stops at a sequence gap", t, func() {
		output := `{"version":1,"sequence":1,"kind":"ready","request":1}
{"version":1,"sequence":2,"kind":"observation","event":"application.terminate","bundle_id":"org.example.App","pid":42,"launched_at":123,"observed_at":124}
{"version":1,"sequence":4,"kind":"ready","request":2}
{"version":1,"sequence":3,"kind":"ready","request":2}`
		signals := make(chan systemSignal, 4)
		readSystemSignals(context.Background(), strings.NewReader(output), signals)
		So(len(signals), ShouldEqual, 2)
		So((<-signals).Kind, ShouldEqual, "ready")
		So((<-signals).PID, ShouldEqual, 42)
	})
}
