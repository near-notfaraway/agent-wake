package store

import (
	"context"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestStoreAdvanceDue(t *testing.T) {
	Convey("Latest policy coalesces due cron occurrences without deleting schedule history", t, func() {
		db := testStore(t)
		defer db.Close()
		base := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		cfg := config.Default()
		cfg.Mode, cfg.QueuePolicy = "repeat", "latest"
		cfg.Trigger = config.TriggerConfig{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}
		e, err := db.CreateEvent(cfg, base)
		So(err, ShouldBeNil)
		So(db.AdvanceDue(base.Add(3*time.Minute), time.Time{}), ShouldBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		So(items[0].Status, ShouldEqual, "superseded")
		So(items[1].Status, ShouldEqual, "superseded")
		So(items[2].Status, ShouldEqual, "queued")
		So(items[2].ScheduledAt.Equal(base.Add(3*time.Minute)), ShouldBeTrue)
		id, err := db.BeginAttempt(base.Add(3*time.Minute), "boot")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, items[2].ID)
		e, err = db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(e.NextAt.Equal(base.Add(4*time.Minute)), ShouldBeTrue)
	})
	Convey("UTC cursors keep the local zone and distinguish both DST fall-back occurrences", t, func() {
		db := testStore(t)
		defer db.Close()
		zone, err := time.LoadLocation("America/New_York")
		So(err, ShouldBeNil)
		previous := time.Local
		time.Local = zone
		defer func() { time.Local = previous }()
		cfg := config.Config{Mode: "repeat", Trigger: config.TriggerConfig{Type: "schedule", Cron: "30 1 * * *", Timezone: "Local"}}
		now := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
		e, err := db.CreateEvent(cfg, now)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-01T05:30:00Z")
		So(db.AdvanceDue(*e.NextAt, time.Time{}), ShouldBeNil)
		e, err = db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-01T06:30:00Z")
		So(db.AdvanceDue(*e.NextAt, time.Time{}), ShouldBeNil)
		e, err = db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-02T06:30:00Z")
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].SourceID, ShouldEqual, "2026-11-01T05:30:00Z")
		So(items[1].SourceID, ShouldEqual, "2026-11-01T06:30:00Z")

		cfg.Trigger.Cron, cfg.Trigger.Timezone = "30 2 * * *", zone.String()
		e, err = db.CreateEvent(cfg, time.Date(2026, 3, 8, 4, 0, 0, 0, time.UTC))
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-03-09T06:30:00Z")
	})
	Convey("Cron cursor writes roll back with registration; pause, stop and sleep never backfill", t, func() {
		db := testStore(t)
		defer db.Close()
		base := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		cfg := config.Config{Name: "fixture", Instructions: "fixture", Agent: "trae", Mode: "repeat",
			Trigger: config.TriggerConfig{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}}
		e, err := db.CreateEvent(cfg, base)
		So(err, ShouldBeNil)
		_, err = db.db.Exec(`CREATE TRIGGER fail_cursor BEFORE UPDATE OF next_at ON events
			BEGIN SELECT RAISE(ABORT,'cursor rollback'); END`)
		So(err, ShouldBeNil)
		So(db.AdvanceDue(base.Add(time.Minute), time.Time{}), ShouldNotBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		got, err := db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(got.NextAt.Equal(*e.NextAt), ShouldBeTrue)
		_, err = db.db.Exec(`DROP TRIGGER fail_cursor`)
		So(err, ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "pause", nil, base, nil)
		So(err, ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "resume", nil, base.Add(2*time.Minute), nil)
		So(err, ShouldBeNil)
		So(db.Recover(base.Add(4*time.Minute), "new-boot"), ShouldBeNil)
		So(db.AdvanceDue(base.Add(6*time.Minute), base.Add(6*time.Minute)), ShouldBeNil)
		rows, err := db.db.Query(`SELECT reason FROM missed_schedules WHERE event_id=? ORDER BY scheduled_at`, e.ID)
		So(err, ShouldBeNil)
		var reasons []string
		for rows.Next() {
			var reason string
			So(rows.Scan(&reason), ShouldBeNil)
			reasons = append(reasons, reason)
		}
		So(rows.Err(), ShouldBeNil)
		So(rows.Close(), ShouldBeNil)
		So(reasons, ShouldResemble, []string{"paused", "paused", "stopped", "stopped", "sleep", "sleep"})
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		So(db.AdvanceDue(base.Add(7*time.Minute), time.Time{}), ShouldBeNil)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		So(items[0].ScheduledAt.Equal(base.Add(7*time.Minute)), ShouldBeTrue)
	})
}
