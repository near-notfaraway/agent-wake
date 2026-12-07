package trigger

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"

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
	Convey("An unlock is accepted without a PID and cannot be a startup snapshot", t, func() {
		signals := make(chan systemSignal, 4)
		output := `{"version":1,"sequence":1,"kind":"observation","event":"session.unlock","session":"501","instance":"unlock-1","observed_at":124}
{"version":1,"sequence":2,"kind":"snapshot","event":"session.unlock","session":"501","instance":"unlock-2","observed_at":125}`
		readSystemSignals(context.Background(), strings.NewReader(output), signals)
		So(len(signals), ShouldEqual, 1)
	})
	Convey("Wake observations need no session but cannot be snapshots", t, func() {
		signals := make(chan systemSignal, 4)
		output := `{"version":1,"sequence":1,"kind":"observation","event":"system.wake","instance":"wake-1","observed_at":124}
{"version":1,"sequence":2,"kind":"snapshot","event":"system.wake","instance":"wake-2","observed_at":125}`
		readSystemSignals(context.Background(), strings.NewReader(output), signals)
		So(len(signals), ShouldEqual, 1)
	})
	Convey("Network restoration has an occurrence identity and cannot be a startup snapshot", t, func() {
		signals := make(chan systemSignal, 4)
		output := `{"version":1,"sequence":1,"kind":"observation","event":"network.online","instance":"network-1","observed_at":124}
{"version":1,"sequence":2,"kind":"snapshot","event":"network.online","instance":"network-2","observed_at":125}`
		readSystemSignals(context.Background(), strings.NewReader(output), signals)
		So(len(signals), ShouldEqual, 1)
	})
}

func TestSystemWatchRequest(t *testing.T) {
	Convey("Session and power rules subscribe without application filters or snapshots", t, func() {
		for _, event := range []string{config.SessionUnlock, config.SystemWake, "network.online"} {
			w := NewSystemWatch()
			w.Apply(store.Event{ID: "unlock", Status: "enabled", Revision: 2, Config: config.Config{
				Trigger: config.TriggerConfig{Type: "system", SystemTrigger: config.SystemTrigger{Event: event}},
			}})
			req, rules, snapshots := w.request(3)
			So(req.Unlock, ShouldEqual, event == config.SessionUnlock)
			So(req.Wake, ShouldEqual, event == config.SystemWake)
			So(req.Network, ShouldEqual, event == config.NetworkOnline)
			So(req.Launch, ShouldBeFalse)
			So(req.Terminate, ShouldBeFalse)
			So(req.Snapshot, ShouldBeFalse)
			So(req.Executables, ShouldBeEmpty)
			So(rules, ShouldResemble, map[string]int64{"unlock": 2})
			So(snapshots, ShouldBeEmpty)
		}
	})
}

func TestSystemWatchExchange(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux source connections are released by restarting the helper")
	}
	Convey("Removing a native Linux source restarts without recording a source failure", t, func() {
		for _, removed := range []string{"unlock", "wake", "network", "app"} {
			w := NewSystemWatch()
			for id, settings := range map[string]config.SystemTrigger{
				"unlock":  {Event: config.SessionUnlock},
				"wake":    {Event: config.SystemWake},
				"app":     {Event: config.ApplicationLaunch, Executable: "/bin/true"},
				"network": {Event: config.NetworkOnline},
			} {
				w.Apply(store.Event{ID: id, Status: "enabled", Revision: 1, Config: config.Config{
					Trigger: config.TriggerConfig{Type: "system", SystemTrigger: settings},
				}})
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			signals := make(chan systemSignal, 4)
			sends := 0
			sourceErr, storageErr := w.exchange(ctx, nil, func(req systemRequest) error {
				sends++
				signals <- systemSignal{Kind: "ready", Request: req.Request}
				w.Apply(store.Event{ID: removed, Status: "canceled"})
				return nil
			}, signals)
			cancel()
			So(sourceErr, ShouldBeNil)
			So(storageErr, ShouldBeNil)
			So(sends, ShouldEqual, 1)
		}
	})
}
