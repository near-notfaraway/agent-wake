package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestTransact(t *testing.T) {
	Convey("Callback failure rolls back and success commits", t, func() {
		db := testStore(t)
		defer db.Close()
		injected := errors.New("rollback fixture")
		err := transact(db.db, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO events(id,config) VALUES('rollback','{}')`)
			So(err, ShouldBeNil)
			return injected
		})
		So(errors.Is(err, injected), ShouldBeTrue)
		var count int
		So(db.db.QueryRow(`SELECT count(*) FROM events`).Scan(&count), ShouldBeNil)
		So(count, ShouldBeZeroValue)
		So(transact(db.db, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO events(id,config) VALUES('commit','{}')`)
			return err
		}), ShouldBeNil)
		So(db.db.QueryRow(`SELECT count(*) FROM events`).Scan(&count), ShouldBeNil)
		So(count, ShouldEqual, 1)
		So(db.Close(), ShouldBeNil)
		So(transact(db.db, func(*sql.Tx) error { t.Fatal("closed DB callback ran"); return nil }), ShouldNotBeNil)
	})
}

func TestOpenStore(t *testing.T) {
	Convey("An empty database initializes the current schema and defaults directly", t, func() {
		db := testStore(t)
		defer db.Close()
		var version, indexes, revision, consumed, sequence, epoch int
		So(db.db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
		So(version, ShouldEqual, 4)
		So(db.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name IN
			('pending_schedule','execution_source','active_source','pending_notification',
			'latest_trigger_error','pending_execution','active_execution_event','occupied_execution')`).Scan(&indexes), ShouldBeNil)
		So(indexes, ShouldEqual, 8)
		_, err := db.db.Exec(`INSERT INTO events(id,config) VALUES('defaults','{}')`)
		So(err, ShouldBeNil)
		var state, hash string
		var baseline sql.NullBool
		So(db.db.QueryRow(`SELECT state,revision,consumed,hook_token_hash,condition_value,condition_sequence,file_epoch
			FROM events WHERE id='defaults'`).Scan(&state, &revision, &consumed, &hash, &baseline, &sequence, &epoch), ShouldBeNil)
		So(state, ShouldEqual, "enabled")
		So(revision, ShouldEqual, 1)
		So(consumed, ShouldBeZeroValue)
		So(hash, ShouldBeEmpty)
		So(baseline.Valid, ShouldBeFalse)
		So(sequence, ShouldBeZeroValue)
		So(epoch, ShouldBeZeroValue)
	})
	Convey("The complete schema preserves history and baselines across reopening", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		db, err := sql.Open("sqlite3", path+"?_foreign_keys=on")
		So(err, ShouldBeNil)
		_, err = db.Exec(schema)
		So(err, ShouldBeNil)
		var version int
		So(db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
		So(version, ShouldEqual, 4)
		_, err = db.Exec(`
			INSERT INTO events(id,config,revision,condition_value,condition_sequence,file_epoch)
			VALUES('fixture','{"mode":"repeat","trigger":{"type":"condition"}}',7,1,12,3);
			INSERT INTO trigger_errors(event_id,revision,occurred_at,reason) VALUES
			('fixture',7,'2026-11-28T00:00:00.000000000Z','older'),
			('fixture',7,'2026-11-28T00:00:01.000000000Z','latest');
			INSERT INTO executions(sequence,id,event_id,snapshot,scheduled_at,registered_at,status,source_id)
			VALUES(42,'history','fixture','{}','2026-11-28T00:00:00.000000000Z',
			'2026-11-28T00:00:00.000000000Z','completed','source');
			INSERT INTO attempts(execution_id,number,started_at,finished_at,result,boot_id)
			VALUES('history',1,'2026-11-28T00:00:00.000000000Z','2026-11-28T00:00:01.000000000Z',
			'{"status":"completed","summary":"saved","artifacts":["fixture.txt"]}','boot-fixture');
			INSERT INTO notifications(id,execution_id,attempt_number,payload,command,work_dir,status,attempts)
			VALUES('notification','history',1,'{}','{}','/tmp','sent',1);
			INSERT INTO missed_schedules(event_id,scheduled_at,reason)
			VALUES('fixture','2026-11-27T00:00:00.000000000Z','stopped');`)
		So(err, ShouldBeNil)
		So(db.Close(), ShouldBeNil)
		for i := 0; i < 2; i++ {
			db, err := Open(path)
			So(err, ShouldBeNil)
			var sequence, baseline, epoch int
			So(db.db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
			So(version, ShouldEqual, 4)
			So(db.db.QueryRow(`SELECT condition_sequence,condition_value,file_epoch FROM events WHERE id='fixture'`).
				Scan(&sequence, &baseline, &epoch), ShouldBeNil)
			So(sequence, ShouldEqual, 12)
			So(baseline, ShouldEqual, 1)
			So(epoch, ShouldEqual, 3)
			got, err := db.GetEvent(context.Background(), "fixture")
			So(err, ShouldBeNil)
			So(got.Revision, ShouldEqual, 7)
			So(got.TriggerError, ShouldEqual, "latest")
			So(db.db.QueryRow(`SELECT sequence FROM executions WHERE id='history'`).Scan(&sequence), ShouldBeNil)
			So(sequence, ShouldEqual, 42)
			detail, err := db.GetExecution(context.Background(), "history")
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "completed")
			So(detail.SourceID, ShouldEqual, "source")
			So(detail.Attempts, ShouldHaveLength, 1)
			So(detail.Attempts[0].Result.Summary, ShouldEqual, "saved")
			So(detail.Attempts[0].Result.Artifacts, ShouldResemble, []string{"fixture.txt"})
			So(detail.Notifications, ShouldHaveLength, 1)
			So(detail.Notifications[0].Status, ShouldEqual, "sent")
			var reason, boot string
			So(db.db.QueryRow(`SELECT reason FROM missed_schedules WHERE event_id='fixture'`).Scan(&reason), ShouldBeNil)
			So(reason, ShouldEqual, "stopped")
			So(db.db.QueryRow(`SELECT boot_id FROM attempts WHERE execution_id='history'`).Scan(&boot), ShouldBeNil)
			So(boot, ShouldEqual, "boot-fixture")
			_, err = db.db.Exec(`INSERT INTO attempts(execution_id,number,started_at) VALUES('missing',1,'now')`)
			So(err, ShouldNotBeNil)
			rows, err := db.db.Query(`PRAGMA foreign_key_check`)
			So(err, ShouldBeNil)
			So(rows.Next(), ShouldBeFalse)
			So(rows.Err(), ShouldBeNil)
			So(rows.Close(), ShouldBeNil)
			So(db.Close(), ShouldBeNil)
		}
	})
	Convey("Unsupported schema versions and missing databases are rejected", t, func() {
		dir := t.TempDir()
		_, err := Open(filepath.Join(dir, "missing.db"))
		So(err, ShouldNotBeNil)
		for _, version := range []int{1, 2, 3, 99} {
			path := filepath.Join(dir, fmt.Sprintf("version-%d.db", version))
			db, err := sql.Open("sqlite3", path)
			So(err, ShouldBeNil)
			_, err = db.Exec(fmt.Sprintf(`CREATE TABLE probe(value TEXT); INSERT INTO probe VALUES('preserved');
				PRAGMA user_version=%d;`, version))
			So(err, ShouldBeNil)
			So(db.Close(), ShouldBeNil)
			_, err = Open(path)
			So(err, ShouldNotBeNil)
			So(err.Error(), ShouldContainSubstring, fmt.Sprintf("unsupported database schema %d", version))
			So(err.Error(), ShouldContainSubstring, "rebuild")
			db, err = sql.Open("sqlite3", path)
			So(err, ShouldBeNil)
			var got int
			var value string
			So(db.QueryRow(`PRAGMA user_version`).Scan(&got), ShouldBeNil)
			So(got, ShouldEqual, version)
			So(db.QueryRow(`SELECT value FROM probe`).Scan(&value), ShouldBeNil)
			So(value, ShouldEqual, "preserved")
			So(db.Close(), ShouldBeNil)
		}
	})
	Convey("Failed initialization rolls back the schema and version marker", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		db, err := sql.Open("sqlite3", path)
		So(err, ShouldBeNil)
		_, err = db.Exec(`CREATE TABLE attempts(probe TEXT)`)
		So(err, ShouldBeNil)
		So(db.Close(), ShouldBeNil)
		_, err = Open(path)
		So(err, ShouldNotBeNil)
		db, err = sql.Open("sqlite3", path)
		So(err, ShouldBeNil)
		defer db.Close()
		var version, tables int
		So(db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
		So(version, ShouldBeZeroValue)
		So(db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&tables), ShouldBeNil)
		So(tables, ShouldEqual, 1)
	})
}

func TestRecoverAttemptBeforeSpawn(t *testing.T) {
	Convey("An ambiguous durable attempt reserves its slot until there is proof of exit", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg := config.Default()
		cfg.Mode, cfg.Trigger.At = "once", now
		_, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		So(db.AdvanceDue(now, time.Time{}), ShouldBeNil)
		id, err := db.BeginAttempt(now, "boot-1")
		So(err, ShouldBeNil)
		So(db.Recover(now.Add(time.Second), "boot-1"), ShouldBeNil)
		detail, err := db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Unverified, ShouldBeTrue)
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		reboot := now.Add(time.Minute)
		So(db.Recover(reboot, "boot-2"), ShouldBeNil)
		detail, err = db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "retry_wait")
		So(detail.Attempts[0].StartedAt.Equal(now), ShouldBeTrue)
		So(detail.Attempts[0].FinishedAt.Equal(reboot), ShouldBeTrue)
		So(detail.RetryAt.Equal(reboot.Add(5*time.Minute)), ShouldBeTrue)
		So(db.Recover(reboot.Add(time.Minute), "boot-2"), ShouldBeNil)
		_, err = db.BeginAttempt(detail.RetryAt.Add(-time.Nanosecond), "boot-2")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		got, err := db.BeginAttempt(*detail.RetryAt, "boot-2")
		So(err, ShouldBeNil)
		So(got, ShouldEqual, id)
	})
	Convey("Missing boot identity preserves an unfinished attempt and its execution slot", t, func() {
		for _, pair := range [][2]string{{"", "boot-2"}, {"boot-1", ""}, {"", ""}} {
			db := testStore(t)
			now := time.Now().UTC()
			cfg := config.Default()
			cfg.Mode, cfg.Trigger.At = "once", now
			_, err := createTestEvent(db, cfg)
			So(err, ShouldBeNil)
			So(db.AdvanceDue(now, time.Time{}), ShouldBeNil)
			id, err := db.BeginAttempt(now, pair[0])
			So(err, ShouldBeNil)
			So(db.Recover(now.Add(time.Second), pair[1]), ShouldBeNil)
			detail, err := db.GetExecution(context.Background(), id)
			So(err, ShouldBeNil)
			So(detail.Status, ShouldEqual, "unknown")
			So(detail.Unverified, ShouldBeTrue)
			So(detail.Attempts[0].FinishedAt, ShouldBeNil)
			var occupied int
			So(db.db.QueryRow(`SELECT count(*) FROM executions WHERE status='running' OR unverified=1`).Scan(&occupied), ShouldBeNil)
			So(occupied, ShouldEqual, 1)
			So(db.Close(), ShouldBeNil)
		}
	})
}

func testStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wake.db")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	So(err, ShouldBeNil)
	So(f.Close(), ShouldBeNil)
	db, err := Open(path)
	So(err, ShouldBeNil)
	return db
}

func createTestEvent(db *Store, cfg config.Config) (Event, error) {
	return db.CreateEvent(cfg, time.Now())
}

func TestCanceledReadsWithOccupiedConnection(t *testing.T) {
	Convey("A canceled query returns even while the store connection is occupied", t, func() {
		db := testStore(t)
		defer db.Close()
		conn, err := db.db.Conn(context.Background())
		So(err, ShouldBeNil)
		defer conn.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		for _, read := range []func(context.Context) error{
			func(ctx context.Context) error { _, err := db.GetEvent(ctx, "missing"); return err },
			func(ctx context.Context) error { _, err := db.ListEvents(ctx); return err },
			func(ctx context.Context) error { _, err := db.ListExecutions(ctx, ""); return err },
			func(ctx context.Context) error { _, err := db.GetExecution(ctx, "missing"); return err },
		} {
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
	})
}
