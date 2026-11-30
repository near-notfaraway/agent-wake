package wake

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"agent-wake/internal/wake/command"
	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func notificationStates(db *storeFixture, id string) ([]store.NotificationState, error) {
	detail, err := db.GetExecution(context.Background(), id)
	return detail.Notifications, err
}

func notificationFixture(t *testing.T, db *storeFixture, now time.Time, command string) (config.Config, string) {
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

func TestSendNotification(t *testing.T) {
	PatchConvey("Committed notifications are retried up to four sends without changing their ID", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		Convey("an empty outbox is a no-op", func() {
			So(sendNotification(context.Background(), db.Store, now), ShouldBeNil)
		})
		Convey("success sends once", func() {
			_, id := notificationFixture(t, db, now, "/usr/bin/true")
			So(db.FinishAttempt(id, now, store.Result{Status: store.StatusCompleted}), ShouldBeNil)
			So(sendNotification(context.Background(), db.Store, now.Add(-time.Nanosecond)), ShouldBeNil)
			So(sendNotification(context.Background(), db.Store, now), ShouldBeNil)
			So(sendNotification(context.Background(), db.Store, now.Add(time.Hour)), ShouldBeNil)
			states, err := notificationStates(db, id)
			So(err, ShouldBeNil)
			So(states[0].Status, ShouldEqual, "sent")
			So(states[0].Attempts, ShouldEqual, 1)
			So(states[0].NextAt, ShouldBeNil)
		})
		Convey("failure schedules retries and ultimately stops", func() {
			_, id := notificationFixture(t, db, now, "/usr/bin/false")
			So(db.FinishAttempt(id, now, store.Result{Status: store.StatusCompleted}), ShouldBeNil)
			states, err := notificationStates(db, id)
			So(err, ShouldBeNil)
			stableID := states[0].ID
			for attempt := 1; attempt <= 4; attempt++ {
				at := now.Add(time.Duration(attempt) * time.Hour)
				So(sendNotification(context.Background(), db.Store, at), ShouldBeNil)
				states, err = notificationStates(db, id)
				So(err, ShouldBeNil)
				So(states[0].ID, ShouldEqual, stableID)
				So(states[0].Attempts, ShouldEqual, attempt)
				So(states[0].Error, ShouldNotBeEmpty)
				if attempt < 4 {
					So(states[0].Status, ShouldEqual, "retry_wait")
					So(states[0].NextAt.Before(at.Add(5*time.Minute)), ShouldBeFalse)
				} else {
					So(states[0].Status, ShouldEqual, "failed")
					So(states[0].NextAt, ShouldBeNil)
				}
			}
		})
		PatchConvey("cancellation during send leaves the pending row intact", func() {
			_, id := notificationFixture(t, db, now, "/usr/bin/true")
			So(db.FinishAttempt(id, now, store.Result{Status: store.StatusCompleted}), ShouldBeNil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := Mock(command.Run).To(func(context.Context, config.CommandConfig, string, io.Reader, io.Writer) error {
				cancel()
				return context.Canceled
			}).Build()
			So(sendNotification(ctx, db.Store, now), ShouldBeNil)
			So(m.Times(), ShouldEqual, 1)
			states, err := notificationStates(db, id)
			So(err, ShouldBeNil)
			So(states[0].Attempts, ShouldBeZeroValue)
			So(states[0].Status, ShouldEqual, "pending")
		})
		Convey("corrupt command data is reported before sending", func() {
			_, id := notificationFixture(t, db, now, "/usr/bin/true")
			So(db.FinishAttempt(id, now, store.Result{Status: store.StatusCompleted}), ShouldBeNil)
			_, err := db.raw.Exec(`UPDATE notifications SET command='broken'`)
			So(err, ShouldBeNil)
			So(sendNotification(context.Background(), db.Store, now), ShouldNotBeNil)
		})
	})
}

func TestServiceWatchNotifications(t *testing.T) {
	PatchConvey("Stopping the watcher preserves pending sends even on storage errors", t, func() {
		db := testStore(t)
		defer db.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		So((&service{store: db.Store}).watchNotifications(ctx), ShouldBeNil)
		PatchConvey("outbox errors do not escape the watcher on shutdown", func() {
			Mock(sendNotification).Return(errors.New("outbox fixture")).Build()
			So((&service{store: db.Store}).watchNotifications(ctx), ShouldBeNil)
		})
	})
}
