package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestStoreListExecutions(t *testing.T) {
	Convey("Cancellation does not wait for an occupied connection", t, func() {
		db := testStore(t)
		defer db.Close()
		assertCanceledRead(t, db, func(ctx context.Context) error {
			_, err := db.ListExecutions(ctx, "")
			return err
		})
	})
}

func TestStoreGetExecution(t *testing.T) {
	Convey("Cancellation does not wait for an occupied connection", t, func() {
		db := testStore(t)
		defer db.Close()
		assertCanceledRead(t, db, func(ctx context.Context) error {
			_, err := db.GetExecution(ctx, "missing")
			return err
		})
	})
}

func TestStoreManageExecution(t *testing.T) {
	Convey("Confirmed manual continuation does not notify for its nonterminal unknown result", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg := config.Default()
		cfg.Mode, cfg.RetryCount, cfg.Trigger.At = "once", 0, now
		cfg.Notification = &config.NotificationConfig{When: []string{"unknown"}, CommandConfig: config.CommandConfig{Command: "/usr/bin/true", TimeoutSeconds: 1}}
		_, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		So(db.AdvanceDue(now, time.Time{}), ShouldBeNil)
		id, err := db.BeginAttempt(now, "boot")
		So(err, ShouldBeNil)
		So(db.Recover(now, "boot"), ShouldBeNil)
		So(db.ManageExecution(id, now.Add(time.Second), true, true), ShouldBeNil)
		detail, err := db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "queued")
		So(detail.Unverified, ShouldBeFalse)
		So(detail.RetryAt, ShouldBeNil)
		So(detail.Attempts, ShouldHaveLength, 1)
		So(detail.Attempts[0].FinishedAt, ShouldNotBeNil)
		So(detail.Attempts[0].Result.Status, ShouldEqual, StatusUnknown)
		So(detail.Notifications, ShouldBeEmpty)

		restarted, err := db.BeginAttempt(now.Add(2*time.Second), "boot")
		So(err, ShouldBeNil)
		So(restarted, ShouldEqual, id)
		So(db.FinishAttempt(id, now.Add(3*time.Second), Result{Status: StatusUnknown}), ShouldBeNil)
		detail, err = db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "unknown")
		So(detail.Notifications, ShouldHaveLength, 1)
		So(detail.Notifications[0].Attempt, ShouldEqual, 2)
		So(detail.Notifications[0].Status, ShouldEqual, "pending")
		var status string
		So(db.db.QueryRow(`SELECT json_extract(payload,'$.status') FROM notifications WHERE execution_id=?`, id).Scan(&status), ShouldBeNil)
		So(status, ShouldEqual, "unknown")
	})
}

func TestRegisterCandidate(t *testing.T) {
	Convey("Independent SQLite connections commit 20 duplicate and two distinct deliveries exactly once per source", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		So(err, ShouldBeNil)
		So(file.Close(), ShouldBeNil)
		first, err := Open(path)
		So(err, ShouldBeNil)
		defer first.Close()
		second, err := Open(path)
		So(err, ShouldBeNil)
		defer second.Close()
		at := time.Now()
		repeating, err := createTestEvent(first, config.Config{Mode: "repeat", Trigger: config.TriggerConfig{Type: "webhook"}})
		So(err, ShouldBeNil)
		once, err := createTestEvent(first, config.Config{Mode: "once", Trigger: config.TriggerConfig{Type: "webhook"}})
		So(err, ShouldBeNil)
		register := func(e Event) {
			const count = 22
			results := make(chan error, count)
			start := make(chan struct{})
			for i := 0; i < count; i++ {
				db := []*Store{first, second}[i%2]
				source := "duplicate"
				if i >= 20 {
					source = []string{"unique-a", "unique-b"}[i-20]
				}
				go func() {
					<-start
					results <- transact(db.db, func(tx *sql.Tx) error {
						id, _, err := registerCandidate(tx, candidate{e.ID, source, e.Revision, at, nil}, at)
						if err == nil && id == "" {
							return errors.New("missing registered execution ID")
						}
						return err
					})
				}()
			}
			close(start)
			for i := 0; i < count; i++ {
				So(<-results, ShouldBeNil)
			}
		}
		register(repeating)
		register(once)
		items, err := second.ListExecutions(context.Background(), repeating.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		items, err = second.ListExecutions(context.Background(), once.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
	})
	Convey("SQLite serializes duplicate registrations while different IDs queue in FIFO order", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		cfg := config.Default()
		cfg.Mode = "repeat"
		event, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		register := func(c candidate) (id string, dupe bool, err error) {
			err = transact(db.db, func(tx *sql.Tx) error {
				var err error
				id, dupe, err = registerCandidate(tx, c, now)
				return err
			})
			return
		}
		c := candidate{event.ID, "duplicate", event.Revision, now, json.RawMessage(`{"fixture":true}`)}
		var wg sync.WaitGroup
		const deliveries = 20
		type registration struct {
			id   string
			dupe bool
			err  error
		}
		results := make(chan registration, deliveries)
		for i := 0; i < deliveries; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				id, dupe, err := register(c)
				results <- registration{id, dupe, err}
			}()
		}
		wg.Wait()
		close(results)
		first := ""
		fresh := 0
		for r := range results {
			So(r.err, ShouldBeNil)
			if first == "" {
				first = r.id
			}
			So(r.id, ShouldEqual, first)
			if !r.dupe {
				fresh++
			}
		}
		So(fresh, ShouldEqual, 1)
		second, dupe, err := register(candidate{event.ID, "different", event.Revision, now, nil})
		So(err, ShouldBeNil)
		So(dupe, ShouldBeFalse)
		id, err := db.BeginAttempt(now, "boot-1")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, first)
		So(db.FinishAttempt(first, now, Result{Status: StatusNeedsUser}), ShouldBeNil)
		_, err = db.BeginAttempt(now, "boot-1")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeTrue)
		So(id, ShouldEqual, first)
		So(db.ManageExecution(first, now, false, false), ShouldBeNil)
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeFalse)
		So(id, ShouldNotEqual, first)
		id, err = db.BeginAttempt(now, "boot-1")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, second)

		cfg.DedupeAfterFinish = true
		permanent, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		c.eventID = permanent.ID
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeFalse)
		So(db.ManageExecution(id, now, false, false), ShouldBeNil)
		same, dupe, err := register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeTrue)
		So(same, ShouldEqual, id)
		c.revision++
		_, _, err = register(c)
		So(err, ShouldNotBeNil)
	})
}

func TestStoreFinishAttempt(t *testing.T) {
	Convey("Finishing an attempt rolls back if its notification cannot be enqueued", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		_, id := notificationFixture(t, db, now, "/usr/bin/true")
		_, err := db.db.Exec(`CREATE TRIGGER reject_notification BEFORE INSERT ON notifications
			BEGIN SELECT RAISE(ABORT,'notification rollback'); END`)
		So(err, ShouldBeNil)
		out := Result{Status: StatusCompleted, Summary: "saved", Artifacts: []string{"fixture.txt"}}
		So(db.FinishAttempt(id, now, out), ShouldNotBeNil)
		detail, err := db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "running")
		So(detail.Attempts, ShouldHaveLength, 1)
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		So(detail.Notifications, ShouldBeEmpty)

		_, err = db.db.Exec(`DROP TRIGGER reject_notification`)
		So(err, ShouldBeNil)
		So(db.FinishAttempt(id, now, out), ShouldBeNil)
		detail, err = db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "completed")
		So(detail.Attempts, ShouldHaveLength, 1)
		So(detail.Notifications, ShouldHaveLength, 1)
	})
}

func TestStoreBeginAttempt(t *testing.T) {
	Convey("Durable reservations enforce two slots even before any process is spawned", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		So(err, ShouldBeNil)
		So(f.Close(), ShouldBeNil)
		db, err := Open(path)
		So(err, ShouldBeNil)
		defer db.Close()
		now := time.Now()
		for i := 0; i < 3; i++ {
			_, err := createTestEvent(db, config.Config{Mode: "once", Trigger: config.TriggerConfig{At: now}})
			So(err, ShouldBeNil)
		}
		So(db.AdvanceDue(now, time.Time{}), ShouldBeNil)
		first, err := db.BeginAttempt(now, "boot-current")
		So(err, ShouldBeNil)
		_, err = db.BeginAttempt(now, "boot-current")
		So(err, ShouldBeNil)
		_, err = db.BeginAttempt(now, "boot-current")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		So(db.FinishAttempt(first, now, Result{Status: StatusCompleted}), ShouldBeNil)
		_, err = db.BeginAttempt(now, "boot-current")
		So(err, ShouldBeNil)
	})
	Convey("Candidate selection uses partial indexes while preserving FIFO and event serialization", t, func() {
		db := testStore(t)
		defer db.Close()
		rows, err := db.db.Query(`EXPLAIN QUERY PLAN SELECT e.id FROM executions e
			WHERE (e.status='queued' OR e.status='retry_wait') AND (e.status='queued' OR e.retry_at <= ?)
			AND (SELECT count(*) FROM executions WHERE status='running' OR unverified=1) < 2
			AND NOT EXISTS (SELECT 1 FROM executions WHERE event_id=e.event_id
				AND sequence < e.sequence AND `+active+`) ORDER BY e.sequence LIMIT 1`, dbTime(time.Now()))
		So(err, ShouldBeNil)
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			So(rows.Scan(&id, &parent, &unused, &detail), ShouldBeNil)
			plan = append(plan, detail)
		}
		So(rows.Err(), ShouldBeNil)
		So(rows.Close(), ShouldBeNil)
		for _, index := range []string{"pending_execution", "occupied_execution", "active_execution_event"} {
			So(strings.Join(plan, "\n"), ShouldContainSubstring, index)
		}
		So(strings.Join(plan, "\n"), ShouldNotContainSubstring, "USE TEMP B-TREE")
	})
}
