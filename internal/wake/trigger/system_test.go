package trigger

import (
	"context"
	"testing"
	"time"

	"agent-wake/internal/wake/config"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSystemWatchRegister(t *testing.T) {
	Convey("System observations match the rule, preserve source identities and use the configured day", t, func() {
		db := testStore(t)
		defer db.Close()
		at := time.Date(2026, 12, 1, 15, 59, 0, 0, time.UTC)
		cfg := config.Config{Mode: "repeat", DedupeAfterFinish: true, Trigger: config.TriggerConfig{
			Type: "system", Timezone: "Asia/Shanghai", SystemTrigger: config.SystemTrigger{
				Event: config.ApplicationLaunch, BundleID: "org.example.App", Dedupe: "day", OnStart: "today",
			},
		}}
		e, err := db.CreateEvent(cfg, at)
		So(err, ShouldBeNil)
		w := NewSystemWatch()
		w.Apply(e)
		signal := systemSignal{Event: config.ApplicationLaunch, BundleID: "org.example.App", PID: 42,
			LaunchedAt: float64(at.Unix()), ObservedAt: float64(at.Unix())}
		old := signal
		old.Kind, old.LaunchedAt = "snapshot", float64(at.Add(-24*time.Hour).Unix())
		recovered := signal
		recovered.Kind = "snapshot"
		for _, msg := range []systemSignal{
			old, recovered,
			{Event: signal.Event, BundleID: "org.example.Other", PID: signal.PID, LaunchedAt: signal.LaunchedAt, ObservedAt: signal.ObservedAt},
			signal, signal,
			{Event: signal.Event, BundleID: signal.BundleID, PID: 43, LaunchedAt: signal.LaunchedAt, ObservedAt: signal.ObservedAt},
			{Event: signal.Event, BundleID: signal.BundleID, PID: 44, LaunchedAt: signal.LaunchedAt + 60, ObservedAt: signal.ObservedAt + 60},
		} {
			So(w.register(db.Store, msg, map[string]int64{e.ID: e.Revision}), ShouldBeNil)
		}
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(len(items), ShouldEqual, 2)
		So(items[0].SourceID, ShouldEndWith, "/2026-12-01")
		So(items[1].SourceID, ShouldEndWith, "/2026-12-02")
		paused, err := db.ManageEvent(e.ID, "pause", nil, at, nil)
		So(err, ShouldBeNil)
		w.Apply(paused)
		signal.ObservedAt += 24 * 3600
		So(w.register(db.Store, signal, map[string]int64{e.ID: e.Revision}), ShouldBeNil)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(len(items), ShouldEqual, 2)
	})
}
