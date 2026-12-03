package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func conditionConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Name, cfg.Instructions, cfg.Agent, cfg.Mode, cfg.WorkDir = "fixture", "task", "trae", "repeat", t.TempDir()
	cfg.Trigger = config.TriggerConfig{Type: "condition", IntervalSeconds: 10,
		CommandConfig: config.CommandConfig{Command: "/bin/test", Args: []string{"-f", "ready"}, TimeoutSeconds: 1}}
	return cfg
}

func assertCanceledRead(t *testing.T, db *Store, read func(context.Context) error) {
	t.Helper()
	conn, err := db.db.Conn(context.Background())
	So(err, ShouldBeNil)
	defer conn.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan error, 1)
	go func() { done <- read(ctx) }()
	select {
	case err := <-done:
		So(errors.Is(err, context.Canceled), ShouldBeTrue)
	case <-time.After(500 * time.Millisecond):
		conn.Close()
		<-done
		t.Fatal("canceled read waited for a database connection")
	}
}

func TestStoreCreateEvent(t *testing.T) {
	Convey("Creation persists its configuration and reports invalid schedules and missing parents", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
		cfg := conditionConfig(t)
		e, err := db.CreateEvent(cfg, now)
		So(err, ShouldBeNil)
		So(e.ID, ShouldHaveLength, 32)
		So(e.Status, ShouldEqual, "enabled")
		got, err := db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(got.Config, ShouldResemble, cfg)
		Convey("a future once schedule has a durable cursor", func() {
			cfg.Mode, cfg.Trigger = "once", config.TriggerConfig{Type: "schedule", At: now.Add(time.Hour)}
			e, err = db.CreateEvent(cfg, now)
			So(err, ShouldBeNil)
			So(e.Status, ShouldEqual, "scheduled")
			So(e.NextAt.Equal(cfg.Trigger.At), ShouldBeTrue)
		})
		Convey("a bad cron is rejected before inserting", func() {
			cfg.Trigger = config.TriggerConfig{Type: "schedule", Cron: "invalid"}
			_, err = db.CreateEvent(cfg, now)
			So(err, ShouldNotBeNil)
			items, err := db.ListEvents(context.Background())
			So(err, ShouldBeNil)
			So(items, ShouldHaveLength, 1)
		})
		Convey("a missing parent rolls back", func() {
			cfg.ParentExecutionID = "missing"
			_, err = db.CreateEvent(cfg, now)
			So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		})
	})
}

func TestStoreGetEvent(t *testing.T) {
	Convey("Missing events and invalid stored values return errors", t, func() {
		db := testStore(t)
		defer db.Close()
		_, err := db.GetEvent(context.Background(), "missing")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		e, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		Convey("malformed configuration", func() {
			_, err = db.db.Exec(`UPDATE events SET config='broken' WHERE id=?`, e.ID)
			So(err, ShouldBeNil)
			_, err = db.GetEvent(context.Background(), e.ID)
			So(err, ShouldNotBeNil)
		})
		Convey("malformed schedule cursor", func() {
			_, err = db.db.Exec(`UPDATE events SET next_at='broken' WHERE id=?`, e.ID)
			So(err, ShouldBeNil)
			_, err = db.GetEvent(context.Background(), e.ID)
			So(err, ShouldNotBeNil)
		})
		Convey("cancellation does not wait for an occupied connection", func() {
			assertCanceledRead(t, db, func(ctx context.Context) error {
				_, err := db.GetEvent(ctx, "missing")
				return err
			})
		})
	})
}

func TestStoreListEvents(t *testing.T) {
	Convey("Lists are nonnil, ordered by insertion and fail on invalid rows", t, func() {
		db := testStore(t)
		defer db.Close()
		items, err := db.ListEvents(context.Background())
		So(err, ShouldBeNil)
		So(items, ShouldResemble, []Event{})
		first, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		second, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		items, err = db.ListEvents(context.Background())
		So(err, ShouldBeNil)
		So(items[0].ID, ShouldEqual, first.ID)
		So(items[1].ID, ShouldEqual, second.ID)
		_, err = db.db.Exec(`UPDATE events SET config='invalid' WHERE id=?`, second.ID)
		So(err, ShouldBeNil)
		_, err = db.ListEvents(context.Background())
		So(err, ShouldNotBeNil)
		Convey("cancellation does not wait for an occupied connection", func() {
			assertCanceledRead(t, db, func(ctx context.Context) error {
				_, err := db.ListEvents(ctx)
				return err
			})
		})
	})
}

func TestStoreListTriggerEvents(t *testing.T) {
	Convey("Watcher queries return enabled unconsumed triggers in insertion order without history", t, func() {
		db := testStore(t)
		defer db.Close()
		var expected []string
		for _, kind := range []string{"condition", "script", "file", "webhook", "schedule"} {
			cfg := conditionConfig(t)
			cfg.Trigger.Type = kind
			e, err := createTestEvent(db, cfg)
			So(err, ShouldBeNil)
			if kind == "condition" || kind == "script" || kind == "file" {
				expected = append(expected, e.ID)
			}
		}
		_, err := db.db.Exec(`INSERT INTO events(id,config,state,consumed) VALUES
			('paused','broken','paused',0),
			('canceled','{"trigger":{"type":"script"}}','canceled',0),
			('consumed','{"trigger":{"type":"file"}}','enabled',1);
			UPDATE events SET revision=5,file_epoch=9;
			DROP TABLE trigger_errors; DROP TABLE missed_schedules;`)
		So(err, ShouldBeNil)
		items, err := db.ListTriggerEvents(context.Background())
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		for i, e := range items {
			So(e.ID, ShouldEqual, expected[i])
			So(e.Revision, ShouldEqual, 5)
			So(e.FileEpoch, ShouldEqual, 9)
			So(e.Status, ShouldEqual, "enabled")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = db.ListTriggerEvents(ctx)
		So(errors.Is(err, context.Canceled), ShouldBeTrue)
	})
}

func TestStoreManageEvent(t *testing.T) {
	Convey("Changing queue policy applies at the next distinct trigger and preserves execution snapshots", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		cfg := conditionConfig(t)
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		first, _, err := db.RegisterTrigger(e.ID, "first", e.Revision, now, now, nil)
		So(err, ShouldBeNil)
		second, _, err := db.RegisterTrigger(e.ID, "second", e.Revision, now, now, nil)
		So(err, ShouldBeNil)
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"queue_policy":"latest"}`), now, nil)
		So(err, ShouldBeNil)
		detail, err := db.GetExecution(context.Background(), first)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "queued")
		So(detail.Snapshot.QueuePolicy, ShouldEqual, "all")
		third, _, err := db.RegisterTrigger(e.ID, "third", e.Revision, now, now, nil)
		So(err, ShouldBeNil)
		for _, id := range []string{first, second} {
			detail, err := db.GetExecution(context.Background(), id)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "superseded")
			So(detail.Snapshot.QueuePolicy, ShouldEqual, "all")
		}
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"queue_policy":"all"}`), now, nil)
		So(err, ShouldBeNil)
		_, _, err = db.RegisterTrigger(e.ID, "fourth", e.Revision, now, now, nil)
		So(err, ShouldBeNil)
		detail, err = db.GetExecution(context.Background(), third)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "queued")
		So(detail.Snapshot.QueuePolicy, ShouldEqual, "latest")
	})
	Convey("Management revisions preserve snapshots and enforce legal state changes", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		e, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "resume", nil, now, nil)
		So(err, ShouldNotBeNil)
		e, err = db.ManageEvent(e.ID, "pause", nil, now, nil)
		So(err, ShouldBeNil)
		So(e.Status, ShouldEqual, "paused")
		So(e.Revision, ShouldEqual, 2)
		_, err = db.ManageEvent(e.ID, "pause", nil, now, nil)
		So(err, ShouldNotBeNil)
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"instructions":"updated"}`), now, nil)
		So(err, ShouldBeNil)
		So(e.Status, ShouldEqual, "paused")
		So(e.Config.Instructions, ShouldEqual, "updated")
		_, err = db.ManageEvent(e.ID, "update", []byte(`{"mode":"once"}`), now, nil)
		So(err, ShouldNotBeNil)
		e, err = db.ManageEvent(e.ID, "resume", nil, now, nil)
		So(err, ShouldBeNil)
		So(e.Status, ShouldEqual, "enabled")
		e, err = db.ManageEvent(e.ID, "cancel", nil, now, nil)
		So(err, ShouldBeNil)
		So(e.Status, ShouldEqual, "canceled")
		So(e.NextAt, ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "update", []byte(`{"instructions":"again"}`), now, nil)
		So(err, ShouldNotBeNil)
	})
}
