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
	Convey("Queue inspection explains event serialization, retry delays and occupied slots", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg := config.Default()
		cfg.Mode, cfg.Trigger.Type = "repeat", "webhook"
		event, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		first, _, err := db.RegisterTrigger(event.ID, "first", event.Revision, now, now.Add(-time.Minute), nil)
		So(err, ShouldBeNil)
		second, _, err := db.RegisterTrigger(event.ID, "second", event.Revision, now, now.Add(-time.Minute), nil)
		So(err, ShouldBeNil)
		read := func(id string) map[string]any {
			items, err := db.ListExecutions(context.Background(), event.ID)
			So(err, ShouldBeNil)
			for _, item := range items {
				if item.ID == id {
					raw, err := json.Marshal(item)
					So(err, ShouldBeNil)
					var data map[string]any
					So(json.Unmarshal(raw, &data), ShouldBeNil)
					queue, ok := data["queue"].(map[string]any)
					So(ok, ShouldBeTrue)
					return queue
				}
			}
			t.Fatal("execution missing from list")
			return nil
		}
		So(read(first)["reason"], ShouldEqual, "ready")
		So(read(first)["waiting_seconds"], ShouldBeGreaterThanOrEqualTo, 60)
		So(read(second)["reason"], ShouldEqual, "event_queued")
		So(read(second)["blocked_by_execution_id"], ShouldEqual, first)
		id, err := db.BeginAttempt(now, "boot")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, first)
		So(read(second)["reason"], ShouldEqual, "event_running")
		So(db.FinishAttempt(first, now, Result{Status: StatusNeedsUser}), ShouldBeNil)
		So(read(second)["reason"], ShouldEqual, "event_needs_user")
		So(db.ManageExecution(first, now, true, false), ShouldBeNil)
		_, err = db.BeginAttempt(now, "boot")
		So(err, ShouldBeNil)
		So(db.FinishAttempt(first, now, Result{Status: StatusFailed}), ShouldBeNil)
		Convey("Retry delay applies to the failed execution and blocks its successor", func() {
			So(read(first)["reason"], ShouldEqual, "retry_delay")
			So(read(first)["waiting_seconds"], ShouldBeLessThan, 5)
			So(read(second)["reason"], ShouldEqual, "event_retry_wait")
		})
		Convey("Unverified exits remain explicit blockers", func() {
			_, err := db.db.Exec(`UPDATE executions SET status='unknown',unverified=1 WHERE id=?`, first)
			So(err, ShouldBeNil)
			So(read(second)["reason"], ShouldEqual, "event_exit_unverified")
			So(read(second)["blocked_by_execution_id"], ShouldEqual, first)
		})
		Convey("Other events occupying both slots explain capacity waits", func() {
			So(db.ManageExecution(first, now, false, false), ShouldBeNil)
			for i := 0; i < 2; i++ {
				e, err := createTestEvent(db, config.Config{Mode: "once", Trigger: config.TriggerConfig{Type: "webhook"}})
				So(err, ShouldBeNil)
				id, _, err := db.RegisterTrigger(e.ID, "slot", e.Revision, now, now, nil)
				So(err, ShouldBeNil)
				_, err = db.db.Exec(`UPDATE executions SET status='running' WHERE id=?`, id)
				So(err, ShouldBeNil)
			}
			So(read(second)["reason"], ShouldEqual, "slots_full")
			So(read(second)["blocked_by_execution_id"], ShouldBeNil)
		})
	})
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
	Convey("Execution detail includes live queue information only while awaiting an attempt", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		event, err := createTestEvent(db, config.Config{Mode: "once", Trigger: config.TriggerConfig{Type: "webhook"}})
		So(err, ShouldBeNil)
		id, _, err := db.RegisterTrigger(event.ID, "first", event.Revision, now, now.Add(-time.Minute), nil)
		So(err, ShouldBeNil)
		detail, err := db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		raw, err := json.Marshal(detail)
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, `"queue":`)
		So(string(raw), ShouldContainSubstring, `"reason":"ready"`)
		_, err = db.BeginAttempt(now, "boot")
		So(err, ShouldBeNil)
		So(db.FinishAttempt(id, now, Result{Status: StatusCompleted}), ShouldBeNil)
		detail, err = db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		raw, err = json.Marshal(detail)
		So(err, ShouldBeNil)
		So(string(raw), ShouldNotContainSubstring, `"queue":`)
		So(detail.Attempts, ShouldHaveLength, 1)
	})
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
	Convey("Latest policy replaces only distinct, never-started work and preserves its history", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg, err := config.ParseStored(`{"mode":"repeat","queue_policy":"latest","trigger":{"type":"webhook"}}`)
		So(err, ShouldBeNil)
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		register := func(source string) string {
			id, duplicate, err := db.RegisterTrigger(e.ID, source, e.Revision, now, now, nil)
			So(err, ShouldBeNil)
			So(duplicate, ShouldBeFalse)
			return id
		}
		first := register("first")
		second := register("second")
		detail, err := db.GetExecution(context.Background(), first)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "superseded")
		So(detail.Attempts, ShouldBeEmpty)
		Convey("Duplicate deliveries do not replace the pending execution", func() {
			id, duplicate, err := db.RegisterTrigger(e.ID, "second", e.Revision, now, now, nil)
			So(err, ShouldBeNil)
			So(duplicate, ShouldBeTrue)
			So(id, ShouldEqual, second)
			detail, err := db.GetExecution(context.Background(), second)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "queued")
		})
		Convey("An unsuccessful insertion leaves the previous queue intact", func() {
			_, err := db.db.Exec(`CREATE TRIGGER fail_execution BEFORE INSERT ON executions
				BEGIN SELECT RAISE(ABORT,'execution rollback'); END`)
			So(err, ShouldBeNil)
			_, _, err = db.RegisterTrigger(e.ID, "third", e.Revision, now, now, nil)
			So(err, ShouldNotBeNil)
			detail, err := db.GetExecution(context.Background(), second)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "queued")
		})
		Convey("Running and previously attempted work retain their original lifecycle", func() {
			id, err := db.BeginAttempt(now, "boot")
			So(err, ShouldBeNil)
			So(id, ShouldEqual, second)
			third := register("third")
			fourth := register("fourth")
			detail, err := db.GetExecution(context.Background(), third)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "superseded")
			detail, err = db.GetExecution(context.Background(), second)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "running")
			Convey("Retries remain ahead of the latest pending trigger", func() {
				So(db.FinishAttempt(second, now, Result{Status: StatusFailed}), ShouldBeNil)
				fifth := register("fifth")
				detail, err := db.GetExecution(context.Background(), second)
				So(err, ShouldBeNil)
				So(detail.Status, ShouldEqual, "retry_wait")
				detail, err = db.GetExecution(context.Background(), fifth)
				So(err, ShouldBeNil)
				So(detail.Queue.Reason, ShouldEqual, "event_retry_wait")
			})
			Convey("Resumed user work is not superseded even though it is queued", func() {
				So(db.FinishAttempt(second, now, Result{Status: StatusNeedsUser}), ShouldBeNil)
				register("fifth")
				detail, err := db.GetExecution(context.Background(), second)
				So(err, ShouldBeNil)
				So(detail.Status, ShouldEqual, "needs_user")
				So(db.ManageExecution(second, now, true, false), ShouldBeNil)
				register("sixth")
				detail, err = db.GetExecution(context.Background(), second)
				So(err, ShouldBeNil)
				So(detail.Status, ShouldEqual, "queued")
				So(detail.Attempts, ShouldHaveLength, 1)
			})
			Convey("Unverified exits are not released by a new trigger", func() {
				So(db.Recover(now, "boot"), ShouldBeNil)
				register("fifth")
				detail, err := db.GetExecution(context.Background(), second)
				So(err, ShouldBeNil)
				So(detail.Status, ShouldEqual, "unknown")
				So(detail.Unverified, ShouldBeTrue)
			})
			Convey("The latest trigger runs after the current attempt finishes", func() {
				So(db.FinishAttempt(second, now, Result{Status: StatusCompleted}), ShouldBeNil)
				id, err := db.BeginAttempt(now, "boot")
				So(err, ShouldBeNil)
				So(id, ShouldEqual, fourth)
			})
		})
	})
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
		latestConfig := config.Default()
		latestConfig.Mode, latestConfig.Trigger.Type = "repeat", "webhook"
		latestConfig.QueuePolicy, latestConfig.DedupeAfterFinish = "latest", true
		latest, err := createTestEvent(first, latestConfig)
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
		register(latest)
		items, err := second.ListExecutions(context.Background(), repeating.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		items, err = second.ListExecutions(context.Background(), once.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		items, err = second.ListExecutions(context.Background(), latest.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		So(items[0].Status, ShouldEqual, "superseded")
		So(items[1].Status, ShouldEqual, "superseded")
		So(items[2].Status, ShouldEqual, "queued")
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
	Convey("Finishing attempts persists retries and final notifications atomically", t, func() {
		Convey("Invalid results retry without notifications until the final attempt", func() {
			for _, finalStatus := range []AttemptStatus{StatusFailed, StatusCompleted} {
				db := testStore(t)
				defer db.Close()
				now := time.Now().UTC()
				cfg := conditionConfig(t)
				cfg.RetryCount, cfg.RetryIntervalSeconds = 2, 1
				cfg.Notification = &config.NotificationConfig{When: []string{"completed", "failed"},
					CommandConfig: config.CommandConfig{Command: "/usr/bin/true", TimeoutSeconds: 1}}
				event, err := createTestEvent(db, cfg)
				So(err, ShouldBeNil)
				accepted, err := db.RegisterObserved(event, "invalid-result", now, nil)
				So(err, ShouldBeNil)
				So(accepted, ShouldBeTrue)
				var id string
				for number := 1; number <= 3; number++ {
					nextID, err := db.BeginAttempt(now, "boot")
					So(err, ShouldBeNil)
					if number == 1 {
						id = nextID
					}
					So(nextID, ShouldEqual, id)
					out := Result{Status: StatusFailed, Reason: "trae_result_invalid"}
					if number == 3 && finalStatus == StatusCompleted {
						out = Result{Status: StatusCompleted, Summary: "valid reminder", Artifacts: []string{}}
					}
					So(db.FinishAttempt(id, now, out), ShouldBeNil)
					detail, err := db.GetExecution(context.Background(), id)
					So(err, ShouldBeNil)
					So(detail.Attempts, ShouldHaveLength, number)
					if number < 3 {
						So(detail.Status, ShouldEqual, "retry_wait")
						So(detail.Notifications, ShouldBeEmpty)
						_, err = db.NextNotification(context.Background(), now)
						So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
						now = *detail.RetryAt
						continue
					}
					So(detail.Status, ShouldEqual, string(finalStatus))
					So(detail.Notifications, ShouldHaveLength, 1)
					So(detail.Notifications[0].Attempt, ShouldEqual, 3)
					pending, err := db.NextNotification(context.Background(), now)
					So(err, ShouldBeNil)
					var payload struct {
						Status  string `json:"status"`
						Summary string `json:"summary"`
					}
					So(json.Unmarshal(pending.Payload, &payload), ShouldBeNil)
					So(payload.Status, ShouldEqual, string(finalStatus))
					if finalStatus == StatusFailed {
						So(payload.Summary, ShouldContainSubstring, "trae_result_invalid")
						So(payload.Summary, ShouldContainSubstring, "3 attempt(s)")
					} else {
						So(payload.Summary, ShouldEqual, "valid reminder")
					}
				}
			}
		})
		Convey("Finishing an attempt rolls back if its notification cannot be enqueued", func() {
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
