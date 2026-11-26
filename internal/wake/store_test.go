package wake

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"agent-wake/internal/agent"
	. "github.com/smartystreets/goconvey/convey"
)

func TestStoreV1Migration(t *testing.T) {
	Convey("Version 1 history and an unfinished attempt survive without launch proof", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		db, err := sql.Open("sqlite3", path)
		So(err, ShouldBeNil)
		_, err = db.Exec(schema + `
			INSERT INTO events VALUES ('e','{"mode":"once"}',NULL),('m','{"mode":"once"}',NULL);
			INSERT INTO executions VALUES ('x','e','{"mode":"once"}','2026-02-01T00:00:00.000000000Z','2026-02-01T00:00:01.000000000Z','running');
			INSERT INTO attempts VALUES ('x','2026-02-01T00:00:02.000000000Z',NULL,NULL);
			INSERT INTO missed_schedules VALUES ('m','2026-02-01T00:00:00.000000000Z');`)
		So(err, ShouldBeNil)
		So(db.Close(), ShouldBeNil)
		db, err = openStore(path)
		So(err, ShouldBeNil)
		defer db.Close()
		So(recoverSchedules(db, time.Now(), "boot-current"), ShouldBeNil)
		detail, err := getExecution(db, "x")
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "unknown")
		So(detail.Attempts, ShouldHaveLength, 1)
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		So(detail.Result.Reason, ShouldEqual, unverifiedReason)
		So(detail.Snapshot.TimeoutSeconds, ShouldEqual, 1800)
		So(detail.SourceID, ShouldEqual, "2026-02-01T00:00:00Z")
		So(manageExecution(db, "x", time.Now(), true, false), ShouldNotBeNil)
		So(manageExecution(db, "x", time.Now(), false, true), ShouldBeNil)
		detail, err = getExecution(db, "x")
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "canceled")
		So(detail.Unverified, ShouldBeFalse)
		missed, err := getEvent(db, "m")
		So(err, ShouldBeNil)
		So(missed.Status, ShouldEqual, "missed")
	})
}

func TestStoreV2Migration(t *testing.T) {
	Convey("A populated M3 database opens directly at version 3 without losing records", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		db, err := sql.Open("sqlite3", path+"?_foreign_keys=on")
		So(err, ShouldBeNil)
		// Create the database exactly as staged M3 did, then populate it at v2.
		_, err = db.Exec(schema + migrateV2 +
			`CREATE UNIQUE INDEX active_source ON executions(event_id,source_id) WHERE ` + active + `;
			PRAGMA user_version=2;`)
		So(err, ShouldBeNil)
		const at = "2026-11-26T10:00:00.000000000Z"
		const later = "2026-11-26T10:05:00.000000000Z"
		_, err = db.Exec(`
			INSERT INTO events(id,config,next_at,state,revision,consumed) VALUES
			  ('run','{"mode":"repeat","instructions":"current","trigger":{"type":"schedule"}}',?,'paused',4,0),
			  ('miss','{"mode":"once","trigger":{"type":"schedule"}}',NULL,'enabled',2,1);
			INSERT INTO executions(sequence,id,event_id,snapshot,scheduled_at,registered_at,status,source_id,context,retry_at)
			  VALUES (17,'execution','run','{"mode":"repeat","instructions":"snapshot","trigger":{"type":"schedule"}}',
			    ?,?,'retry_wait','legacy-source','{"label":"fixture"}',?);
			INSERT INTO attempts(execution_id,number,started_at,finished_at,result,boot_id) VALUES
			  ('execution',1,?,?,'{"status":"failed","summary":"first"}','boot-1'),
			  ('execution',2,?,?,'{"status":"unknown","summary":"second","artifacts":["fixture.txt"]}','boot-2');
			INSERT INTO missed_schedules VALUES ('miss',?);`, later, at, at, later, at, at, at, at, at)
		So(err, ShouldBeNil)
		var version int
		So(db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
		So(version, ShouldEqual, 2)
		So(db.Close(), ShouldBeNil)

		db, err = openStore(path)
		So(err, ShouldBeNil)
		defer db.Close()
		So(db.QueryRow(`PRAGMA user_version`).Scan(&version), ShouldBeNil)
		So(version, ShouldEqual, 3)
		e, err := getEvent(db, "run")
		So(err, ShouldBeNil)
		So(e.Status, ShouldEqual, "paused")
		So(e.Revision, ShouldEqual, 4)
		So(e.Config.Instructions, ShouldEqual, "current")
		var cursor, hash string
		var sequence int
		var last sql.NullBool
		So(db.QueryRow(`SELECT next_at,hook_token_hash,condition_sequence,condition_value FROM events WHERE id='run'`).
			Scan(&cursor, &hash, &sequence, &last), ShouldBeNil)
		So(cursor, ShouldEqual, later)
		So(hash, ShouldBeEmpty)
		So(sequence, ShouldBeZeroValue)
		So(last.Valid, ShouldBeFalse)
		missed, err := getEvent(db, "miss")
		So(err, ShouldBeNil)
		So(missed.Status, ShouldEqual, "missed")
		So(missed.MissedReason, ShouldEqual, "legacy")
		So(dbTime(*missed.MissedAt), ShouldEqual, at)
		detail, err := getExecution(db, "execution")
		So(err, ShouldBeNil)
		So(detail.EventID, ShouldEqual, "run")
		So(detail.Status, ShouldEqual, "retry_wait")
		So(detail.SourceID, ShouldEqual, "legacy-source")
		So(dbTime(*detail.RetryAt), ShouldEqual, later)
		So(detail.Snapshot.Instructions, ShouldEqual, "snapshot")
		So(string(detail.Context.Data), ShouldEqual, `{"label":"fixture"}`)
		So(detail.Attempts, ShouldHaveLength, 2)
		So(detail.Attempts[0].Result.Summary, ShouldEqual, "first")
		So(detail.Attempts[1].Number, ShouldEqual, 2)
		So(detail.Attempts[1].Result.Artifacts, ShouldResemble, []string{"fixture.txt"})
		So(detail.Notifications, ShouldBeEmpty)
		var boot string
		So(db.QueryRow(`SELECT e.sequence,a.boot_id FROM executions e JOIN attempts a ON a.execution_id=e.id
			WHERE e.id='execution' AND a.number=2`).Scan(&sequence, &boot), ShouldBeNil)
		So(sequence, ShouldEqual, 17)
		So(boot, ShouldEqual, "boot-2")
		rows, err := db.Query(`PRAGMA foreign_key_check`)
		So(err, ShouldBeNil)
		So(rows.Next(), ShouldBeFalse)
		So(rows.Err(), ShouldBeNil)
		So(rows.Close(), ShouldBeNil)
	})
}

func TestManageExecution(t *testing.T) {
	Convey("Confirmed manual continuation does not notify for its nonterminal unknown result", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg := defaultConfig()
		cfg.Mode, cfg.RetryCount, cfg.Trigger.At = "once", 0, now
		cfg.Notification = &notificationConfig{When: []string{"unknown"}, commandConfig: commandConfig{Command: "/usr/bin/true", TimeoutSeconds: 1}}
		_, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		So(registerDue(db, now), ShouldBeNil)
		id, err := beginAttempt(db, now, "boot")
		So(err, ShouldBeNil)
		So(recoverSchedules(db, now, "boot"), ShouldBeNil)
		So(manageExecution(db, id, now.Add(time.Second), true, true), ShouldBeNil)
		detail, err := getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "queued")
		So(detail.Unverified, ShouldBeFalse)
		So(detail.RetryAt, ShouldBeNil)
		So(detail.Attempts, ShouldHaveLength, 1)
		So(detail.Attempts[0].FinishedAt, ShouldNotBeNil)
		So(detail.Attempts[0].Result.Status, ShouldEqual, agent.Unknown)
		So(detail.Notifications, ShouldBeEmpty)

		restarted, err := beginAttempt(db, now.Add(2*time.Second), "boot")
		So(err, ShouldBeNil)
		So(restarted, ShouldEqual, id)
		So(finishAttempt(db, id, now.Add(3*time.Second), result{Status: agent.Unknown}), ShouldBeNil)
		detail, err = getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "unknown")
		So(detail.Notifications, ShouldHaveLength, 1)
		So(detail.Notifications[0].Attempt, ShouldEqual, 2)
		So(detail.Notifications[0].Status, ShouldEqual, "pending")
		var status string
		So(db.QueryRow(`SELECT json_extract(payload,'$.status') FROM notifications WHERE execution_id=?`, id).Scan(&status), ShouldBeNil)
		So(status, ShouldEqual, "unknown")
	})
}

func TestM4ScheduleCursor(t *testing.T) {
	Convey("UTC cursors keep the local zone and distinguish both DST fall-back occurrences", t, func() {
		db := testStore(t)
		defer db.Close()
		zone, err := time.LoadLocation("America/New_York")
		So(err, ShouldBeNil)
		previous := time.Local
		time.Local = zone
		defer func() { time.Local = previous }()
		cfg := Config{Mode: "repeat", Trigger: Schedule{Type: "schedule", Cron: "30 1 * * *", Timezone: "Local"}}
		now := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
		e, err := createEventAt(db, cfg, now)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-01T05:30:00Z")
		So(registerDue(db, *e.NextAt), ShouldBeNil)
		e, err = getEvent(db, e.ID)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-01T06:30:00Z")
		So(registerDue(db, *e.NextAt), ShouldBeNil)
		e, err = getEvent(db, e.ID)
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-11-02T06:30:00Z")
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].SourceID, ShouldEqual, "2026-11-01T05:30:00Z")
		So(items[1].SourceID, ShouldEqual, "2026-11-01T06:30:00Z")

		cfg.Trigger.Cron, cfg.Trigger.Timezone = "30 2 * * *", zone.String()
		e, err = createEventAt(db, cfg, time.Date(2026, 3, 8, 4, 0, 0, 0, time.UTC))
		So(err, ShouldBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2026-03-09T06:30:00Z")
	})
	Convey("Cron cursor writes roll back with registration; pause, stop and sleep never backfill", t, func() {
		db := testStore(t)
		defer db.Close()
		base := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		cfg := Config{Name: "fixture", Instructions: "fixture", Agent: "trae", Mode: "repeat",
			Trigger: Schedule{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}}
		e, err := createEventAt(db, cfg, base)
		So(err, ShouldBeNil)
		_, err = db.Exec(`CREATE TRIGGER fail_cursor BEFORE UPDATE OF next_at ON events
			BEGIN SELECT RAISE(ABORT,'cursor rollback'); END`)
		So(err, ShouldBeNil)
		So(registerDue(db, base.Add(time.Minute)), ShouldNotBeNil)
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		got, err := getEvent(db, e.ID)
		So(err, ShouldBeNil)
		So(got.NextAt.Equal(*e.NextAt), ShouldBeTrue)
		_, err = db.Exec(`DROP TRIGGER fail_cursor`)
		So(err, ShouldBeNil)
		_, err = manageEvent(db, e.ID, "pause", nil, base)
		So(err, ShouldBeNil)
		_, err = manageEvent(db, e.ID, "resume", nil, base.Add(2*time.Minute))
		So(err, ShouldBeNil)
		So(recoverSchedules(db, base.Add(4*time.Minute), "new-boot"), ShouldBeNil)
		So(advanceDue(db, base.Add(6*time.Minute), base.Add(6*time.Minute)), ShouldBeNil)
		rows, err := db.Query(`SELECT reason FROM missed_schedules WHERE event_id=? ORDER BY scheduled_at`, e.ID)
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
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		So(registerDue(db, base.Add(7*time.Minute)), ShouldBeNil)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		So(items[0].ScheduledAt.Equal(base.Add(7*time.Minute)), ShouldBeTrue)
	})
}

func TestM4ConcurrentSQLiteWriters(t *testing.T) {
	Convey("Independent SQLite connections commit 20 duplicate and two distinct deliveries exactly once per source", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		file, err := privateFile(path)
		So(err, ShouldBeNil)
		So(file.Close(), ShouldBeNil)
		first, err := openStore(path)
		So(err, ShouldBeNil)
		defer first.Close()
		second, err := openStore(path)
		So(err, ShouldBeNil)
		defer second.Close()
		at := time.Now()
		repeating, err := createEvent(first, Config{Mode: "repeat", Trigger: Schedule{Type: "webhook"}})
		So(err, ShouldBeNil)
		once, err := createEvent(first, Config{Mode: "once", Trigger: Schedule{Type: "webhook"}})
		So(err, ShouldBeNil)
		register := func(e event) {
			const count = 22
			results := make(chan error, count)
			start := make(chan struct{})
			for i := 0; i < count; i++ {
				db := []*sql.DB{first, second}[i%2]
				source := "duplicate"
				if i >= 20 {
					source = []string{"unique-a", "unique-b"}[i-20]
				}
				go func() {
					<-start
					results <- transact(db, func(tx *sql.Tx) error {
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
		items, err := listExecutions(second, repeating.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 3)
		items, err = listExecutions(second, once.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
	})
}

func TestRegisterCandidate(t *testing.T) {
	Convey("SQLite serializes duplicate registrations while different IDs queue in FIFO order", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		cfg := defaultConfig()
		cfg.Mode = "repeat"
		event, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		register := func(c candidate) (id string, dupe bool, err error) {
			err = transact(db, func(tx *sql.Tx) error {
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
		id, err := beginAttempt(db, now, "boot-1")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, first)
		So(finishAttempt(db, first, now, result{Status: agent.NeedsUser}), ShouldBeNil)
		_, err = beginAttempt(db, now, "boot-1")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeTrue)
		So(id, ShouldEqual, first)
		So(manageExecution(db, first, now, false, false), ShouldBeNil)
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeFalse)
		So(id, ShouldNotEqual, first)
		id, err = beginAttempt(db, now, "boot-1")
		So(err, ShouldBeNil)
		So(id, ShouldEqual, second)

		cfg.DedupeAfterFinish = true
		permanent, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		c.eventID = permanent.ID
		id, dupe, err = register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeFalse)
		So(manageExecution(db, id, now, false, false), ShouldBeNil)
		same, dupe, err := register(c)
		So(err, ShouldBeNil)
		So(dupe, ShouldBeTrue)
		So(same, ShouldEqual, id)
		c.revision++
		_, _, err = register(c)
		So(err, ShouldNotBeNil)
	})
}

func TestRecoverAttemptBeforeSpawn(t *testing.T) {
	Convey("An ambiguous durable attempt reserves its slot until there is proof of exit", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now().UTC()
		cfg := defaultConfig()
		cfg.Mode, cfg.Trigger.At = "once", now
		_, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		So(registerDue(db, now), ShouldBeNil)
		id, err := beginAttempt(db, now, "boot-1")
		So(err, ShouldBeNil)
		So(recoverSchedules(db, now.Add(time.Second), "boot-1"), ShouldBeNil)
		detail, err := getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Unverified, ShouldBeTrue)
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		reboot := now.Add(time.Minute)
		So(recoverSchedules(db, reboot, "boot-2"), ShouldBeNil)
		detail, err = getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "retry_wait")
		So(detail.Attempts[0].StartedAt.Equal(now), ShouldBeTrue)
		So(detail.Attempts[0].FinishedAt.Equal(reboot), ShouldBeTrue)
		So(detail.RetryAt.Equal(reboot.Add(5*time.Minute)), ShouldBeTrue)
		So(recoverSchedules(db, reboot.Add(time.Minute), "boot-2"), ShouldBeNil)
		_, err = beginAttempt(db, detail.RetryAt.Add(-time.Nanosecond), "boot-2")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		got, err := beginAttempt(db, *detail.RetryAt, "boot-2")
		So(err, ShouldBeNil)
		So(got, ShouldEqual, id)
	})
}

func testStore(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wake.db")
	f, err := privateFile(path)
	So(err, ShouldBeNil)
	So(f.Close(), ShouldBeNil)
	db, err := openStore(path)
	So(err, ShouldBeNil)
	return db
}

func TestStoreSlots(t *testing.T) {
	Convey("Durable reservations enforce two slots even before any process is spawned", t, func() {
		path := filepath.Join(t.TempDir(), "wake.db")
		f, err := privateFile(path)
		So(err, ShouldBeNil)
		So(f.Close(), ShouldBeNil)
		db, err := openStore(path)
		So(err, ShouldBeNil)
		defer db.Close()
		now := time.Now()
		for i := 0; i < 3; i++ {
			_, err := createEvent(db, Config{Mode: "once", Trigger: Schedule{At: now}})
			So(err, ShouldBeNil)
		}
		So(registerDue(db, now), ShouldBeNil)
		first, err := beginAttempt(db, now, "boot-current")
		So(err, ShouldBeNil)
		_, err = beginAttempt(db, now, "boot-current")
		So(err, ShouldBeNil)
		_, err = beginAttempt(db, now, "boot-current")
		So(errors.Is(err, sql.ErrNoRows), ShouldBeTrue)
		So(finishAttempt(db, first, now, result{Status: agent.Completed}), ShouldBeNil)
		_, err = beginAttempt(db, now, "boot-current")
		So(err, ShouldBeNil)
	})
}
