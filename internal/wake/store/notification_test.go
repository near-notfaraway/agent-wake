package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func notificationFixture(t *testing.T, db *Store, now time.Time, command string) (config.Config, string) {
	t.Helper()
	cfg := conditionConfig(t)
	cfg.Notification = &config.NotificationConfig{When: []string{"completed"},
		CommandConfig: config.CommandConfig{Command: command, TimeoutSeconds: 1}}
	e, err := createTestEvent(db, cfg)
	So(err, ShouldBeNil)
	accepted, err := db.RegisterObserved(e, "fixture", now, nil)
	So(err, ShouldBeNil)
	So(accepted, ShouldBeTrue)
	id, err := db.BeginAttempt(now, "boot")
	So(err, ShouldBeNil)
	return cfg, id
}

func TestEnqueueNotification(t *testing.T) {
	Convey("Only selected terminal outcomes enter the outbox with a stable payload", t, func() {
		Convey("Adapter failures report the final status, reason and attempt count", func() {
			for _, status := range []string{"failed", "unknown"} {
				db := testStore(t)
				defer db.Close()
				now := time.Now()
				cfg, id := notificationFixture(t, db, now, "/usr/bin/true")
				cfg.Notification.When = []string{status}
				So(transact(db.db, func(tx *sql.Tx) error {
					return enqueueNotification(tx, cfg, id, 1, now, status, Result{Reason: "trae_result_invalid"})
				}), ShouldBeNil)
				pending, err := db.NextNotification(context.Background(), now)
				So(err, ShouldBeNil)
				var payload struct {
					Status    string   `json:"status"`
					Summary   string   `json:"summary"`
					Artifacts []string `json:"artifacts"`
				}
				So(json.Unmarshal(pending.Payload, &payload), ShouldBeNil)
				So(payload.Status, ShouldEqual, status)
				So(payload.Summary, ShouldContainSubstring, status)
				So(payload.Summary, ShouldContainSubstring, "1 attempt(s)")
				So(payload.Summary, ShouldContainSubstring, "trae_result_invalid")
				So(payload.Artifacts, ShouldResemble, []string{})
			}
		})
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		cfg, id := notificationFixture(t, db, now, "/usr/bin/true")
		for _, cfg := range []config.Config{{}, {Notification: &config.NotificationConfig{When: []string{"failed"}}}} {
			So(transact(db.db, func(tx *sql.Tx) error {
				return enqueueNotification(tx, cfg, id, 1, now, "completed", Result{})
			}), ShouldBeNil)
		}
		states, err := executionNotifications(context.Background(), db.db, id)
		So(err, ShouldBeNil)
		So(states, ShouldBeEmpty)
		So(transact(db.db, func(tx *sql.Tx) error {
			return enqueueNotification(tx, cfg, id, 1, now, "completed", Result{Summary: "saved"})
		}), ShouldBeNil)
		var raw, work string
		So(db.db.QueryRow(`SELECT payload,work_dir FROM notifications WHERE execution_id=?`, id).Scan(&raw, &work), ShouldBeNil)
		var payload struct {
			NotificationID string   `json:"notification_id"`
			ExecutionID    string   `json:"execution_id"`
			Summary        string   `json:"summary"`
			Artifacts      []string `json:"artifacts"`
		}
		So(json.Unmarshal([]byte(raw), &payload), ShouldBeNil)
		So(payload.NotificationID, ShouldHaveLength, 32)
		So(payload.ExecutionID, ShouldEqual, id)
		So(payload.Summary, ShouldEqual, "saved")
		So(payload.Artifacts, ShouldResemble, []string{})
		So(work, ShouldEqual, cfg.WorkDir)
		So(transact(db.db, func(tx *sql.Tx) error {
			return enqueueNotification(tx, cfg, "missing", 1, now, "completed", Result{})
		}), ShouldNotBeNil)
	})
}

func TestExecutionNotifications(t *testing.T) {
	Convey("Outbox metadata reports next send time and rejects corrupt times", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		_, id := notificationFixture(t, db, now, "/usr/bin/true")
		So(db.FinishAttempt(id, now, Result{Status: StatusCompleted}), ShouldBeNil)
		states, err := executionNotifications(context.Background(), db.db, id)
		So(err, ShouldBeNil)
		So(states, ShouldHaveLength, 1)
		So(states[0].Status, ShouldEqual, "pending")
		So(states[0].NextAt.Equal(now), ShouldBeTrue)
		_, err = db.db.Exec(`UPDATE notifications SET next_at='bad'`)
		So(err, ShouldBeNil)
		_, err = executionNotifications(context.Background(), db.db, id)
		So(err, ShouldNotBeNil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = executionNotifications(ctx, db.db, id)
		So(errors.Is(err, context.Canceled), ShouldBeTrue)
	})
}
