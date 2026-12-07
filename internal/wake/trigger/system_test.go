package trigger

import (
	"context"
	"encoding/json"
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
	Convey("Separate unlocks enqueue separately while duplicate observations do not", t, func() {
		db := testStore(t)
		defer db.Close()
		at := time.Date(2026, 12, 1, 15, 59, 0, 0, time.UTC)
		for _, dedupe := range []string{"occurrence", "day"} {
			cfg := config.Config{Mode: "repeat", DedupeAfterFinish: true, Trigger: config.TriggerConfig{
				Type: "system", Timezone: "Asia/Shanghai", SystemTrigger: config.SystemTrigger{
					Event: "session.unlock", Dedupe: dedupe,
				},
			}}
			e, err := db.CreateEvent(cfg, at)
			So(err, ShouldBeNil)
			w := NewSystemWatch()
			w.Apply(e)
			for _, raw := range []string{
				`{"event":"session.unlock","session":"501","instance":"first","observed_at":1796137200}`,
				`{"event":"session.unlock","session":"501","instance":"first","observed_at":1796137200}`,
				`{"event":"session.unlock","session":"another-session","instance":"second","observed_at":1796137201}`,
				`{"event":"session.unlock","session":"501","instance":"third","observed_at":1796223600}`,
			} {
				var msg systemSignal
				So(json.Unmarshal([]byte(raw), &msg), ShouldBeNil)
				So(w.register(db.Store, msg, map[string]int64{e.ID: e.Revision}), ShouldBeNil)
			}
			items, err := db.ListExecutions(context.Background(), e.ID)
			So(err, ShouldBeNil)
			expected := 3
			if dedupe == "day" {
				expected = 2
			}
			So(len(items), ShouldEqual, expected)
			detail, err := db.GetExecution(context.Background(), items[0].ID)
			So(err, ShouldBeNil)
			var source map[string]any
			So(json.Unmarshal(detail.Context.Data, &source), ShouldBeNil)
			So(source["time_basis"], ShouldEqual, "observed_at")
			So(source["session"], ShouldNotBeEmpty)
			So(source["instance"], ShouldNotBeEmpty)
			So(source["pid"], ShouldBeNil)
			So(source["launched_at"], ShouldBeNil)
		}
	})
	Convey("Wake and network restoration have separate identities from unlocks", t, func() {
		db := testStore(t)
		defer db.Close()
		at := time.Date(2026, 12, 1, 15, 59, 0, 0, time.UTC)
		for _, event := range []string{config.SystemWake, config.NetworkOnline} {
			for _, dedupe := range []string{"occurrence", "day"} {
				cfg := config.Config{Mode: "repeat", DedupeAfterFinish: true, Trigger: config.TriggerConfig{
					Type: "system", Timezone: "Asia/Shanghai", SystemTrigger: config.SystemTrigger{
						Event: event, Dedupe: dedupe,
					},
				}}
				e, err := db.CreateEvent(cfg, at)
				So(err, ShouldBeNil)
				w := NewSystemWatch()
				w.Apply(e)
				for _, msg := range []systemSignal{
					{Event: config.SessionUnlock, Session: "501", Instance: "first", ObservedAt: float64(at.Unix())},
					{Event: event, Instance: "first", ObservedAt: float64(at.Unix())},
					{Event: event, Instance: "first", ObservedAt: float64(at.Unix())},
					{Event: event, Instance: "second", ObservedAt: float64(at.Add(time.Second).Unix())},
					{Event: event, Instance: "third", ObservedAt: float64(at.Add(24 * time.Hour).Unix())},
				} {
					So(w.register(db.Store, msg, map[string]int64{e.ID: e.Revision}), ShouldBeNil)
				}
				items, err := db.ListExecutions(context.Background(), e.ID)
				So(err, ShouldBeNil)
				expected := 3
				if dedupe == "day" {
					expected = 2
				}
				So(len(items), ShouldEqual, expected)
				detail, err := db.GetExecution(context.Background(), items[0].ID)
				So(err, ShouldBeNil)
				var source map[string]any
				So(json.Unmarshal(detail.Context.Data, &source), ShouldBeNil)
				So(source["event"], ShouldEqual, event)
				So(source["time_basis"], ShouldEqual, "observed_at")
				So(source["instance"], ShouldNotBeEmpty)
				So(source["session"], ShouldBeNil)
				So(source["pid"], ShouldBeNil)
				So(source["launched_at"], ShouldBeNil)
			}
		}
	})
}
