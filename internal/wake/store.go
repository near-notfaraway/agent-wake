package wake

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"agent-wake/internal/agent"
	_ "github.com/mattn/go-sqlite3"
)

const schema = `
CREATE TABLE events (
  id TEXT PRIMARY KEY,
  config TEXT NOT NULL,
  next_at TEXT
);
CREATE TABLE executions (
  id TEXT PRIMARY KEY,
  event_id TEXT NOT NULL UNIQUE REFERENCES events(id),
  snapshot TEXT NOT NULL,
  scheduled_at TEXT NOT NULL,
  registered_at TEXT NOT NULL,
  status TEXT NOT NULL
);
CREATE TABLE attempts (
  execution_id TEXT PRIMARY KEY REFERENCES executions(id),
  started_at TEXT NOT NULL,
  finished_at TEXT,
  result TEXT
);
CREATE TABLE missed_schedules (
  event_id TEXT PRIMARY KEY REFERENCES events(id),
  scheduled_at TEXT NOT NULL
);
CREATE INDEX pending_schedule ON events(next_at) WHERE next_at IS NOT NULL;
PRAGMA user_version = 1;
`

const migrateV2 = `
ALTER TABLE events ADD COLUMN state TEXT NOT NULL DEFAULT 'enabled';
ALTER TABLE events ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
ALTER TABLE events ADD COLUMN consumed INTEGER NOT NULL DEFAULT 0;
UPDATE events SET consumed=1 WHERE next_at IS NULL;
CREATE TABLE executions_v2 (
  sequence INTEGER PRIMARY KEY,
  id TEXT NOT NULL UNIQUE,
  event_id TEXT NOT NULL REFERENCES events(id),
  snapshot TEXT NOT NULL,
  scheduled_at TEXT NOT NULL,
  registered_at TEXT NOT NULL,
  status TEXT NOT NULL,
  source_id TEXT NOT NULL,
  context TEXT,
  retry_at TEXT,
  unverified INTEGER NOT NULL DEFAULT 0,
  stop_requested INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE attempts_v2 (
  execution_id TEXT NOT NULL REFERENCES executions_v2(id),
  number INTEGER NOT NULL,
  started_at TEXT NOT NULL,
  finished_at TEXT,
  result TEXT,
  boot_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(execution_id, number)
);
INSERT INTO executions_v2(rowid,id,event_id,snapshot,scheduled_at,registered_at,status,source_id,unverified)
SELECT e.rowid,e.id,e.event_id,e.snapshot,e.scheduled_at,e.registered_at,e.status,
       CASE WHEN substr(e.scheduled_at,21,9)='000000000' THEN substr(e.scheduled_at,1,19)||'Z'
            ELSE rtrim(substr(e.scheduled_at,1,29),'0')||'Z' END,
       EXISTS(SELECT 1 FROM attempts a WHERE a.execution_id=e.id AND a.finished_at IS NULL
              AND json_extract(a.result,'$.reason')='subprocess_exit_unverified')
FROM executions e ORDER BY e.rowid;
INSERT INTO attempts_v2(execution_id,number,started_at,finished_at,result)
SELECT execution_id,1,started_at,finished_at,result FROM attempts;
DROP TABLE attempts;
DROP TABLE executions;
ALTER TABLE executions_v2 RENAME TO executions;
ALTER TABLE attempts_v2 RENAME TO attempts;
CREATE INDEX execution_source ON executions(event_id,source_id);
`

const migrateV3 = `
ALTER TABLE events ADD COLUMN hook_token_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN condition_value INTEGER;
ALTER TABLE events ADD COLUMN condition_sequence INTEGER NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN file_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE missed_schedules RENAME TO missed_schedules_v2;
CREATE TABLE missed_schedules (
  event_id TEXT NOT NULL REFERENCES events(id),
  scheduled_at TEXT NOT NULL,
  reason TEXT NOT NULL,
  PRIMARY KEY(event_id, scheduled_at)
);
INSERT INTO missed_schedules SELECT event_id,scheduled_at,'legacy' FROM missed_schedules_v2;
DROP TABLE missed_schedules_v2;
CREATE TABLE trigger_errors (
  sequence INTEGER PRIMARY KEY,
  event_id TEXT NOT NULL REFERENCES events(id),
  revision INTEGER NOT NULL,
  occurred_at TEXT NOT NULL,
  reason TEXT NOT NULL
);
CREATE TABLE notifications (
  id TEXT PRIMARY KEY,
  execution_id TEXT NOT NULL,
  attempt_number INTEGER NOT NULL,
  payload TEXT NOT NULL,
  command TEXT NOT NULL,
  work_dir TEXT NOT NULL,
  next_at TEXT,
  attempts INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'pending',
  last_error TEXT,
  FOREIGN KEY(execution_id,attempt_number) REFERENCES attempts(execution_id,number),
  UNIQUE(execution_id,attempt_number)
);
CREATE INDEX pending_notification ON notifications(next_at) WHERE next_at IS NOT NULL;
PRAGMA user_version=3;
`

const active = `(status IN ('queued','running','retry_wait','needs_user') OR unverified=1)`

const dbTimeLayout = "2006-01-02T15:04:05.000000000Z"

func dbTime(at time.Time) string { return at.UTC().Format(dbTimeLayout) }

func openStore(path string) (*sql.DB, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw&_foreign_keys=on&_busy_timeout=1000&_txlock=immediate"}
	db, err := sql.Open("sqlite3", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := transact(db, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.Exec(schema); err != nil {
				return err
			}
			fallthrough
		case 1:
			if _, err := tx.Exec(migrateV2 + `CREATE UNIQUE INDEX active_source ON executions(event_id,source_id) WHERE ` + active + `; PRAGMA user_version=2;`); err != nil {
				return err
			}
			fallthrough
		case 2:
			_, err := tx.Exec(migrateV3)
			return err
		case 3:
			return nil
		default:
			return fmt.Errorf("unsupported database schema %d", version)
		}
	}); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func transact(db *sql.DB, run func(*sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type event struct {
	ID           string     `json:"event_id"`
	Config       Config     `json:"config"`
	Status       string     `json:"status"`
	NextAt       *time.Time `json:"next_at"`
	MissedAt     *time.Time `json:"missed_at,omitempty"`
	Revision     int64      `json:"revision"`
	MissedReason string     `json:"missed_reason,omitempty"`
	TriggerError string     `json:"trigger_error,omitempty"`
	consumed     bool
	fileEpoch    int64
}

func createEvent(db *sql.DB, cfg Config) (event, error) {
	return createEventAt(db, cfg, time.Now())
}

func createEventAt(db *sql.DB, cfg Config, now time.Time) (event, error) {
	e := event{Status: "enabled", Revision: 1}
	var next any
	at, err := cfg.Trigger.next(now)
	if err != nil {
		return e, &Problem{"invalid_argument", err.Error()}
	}
	if !at.IsZero() {
		e.Status, e.NextAt = "scheduled", &at
		next = dbTime(at)
	}
	err = transact(db, func(tx *sql.Tx) error {
		if cfg.ParentExecutionID != "" {
			parent := parentSnapshot{ExecutionID: cfg.ParentExecutionID}
			var outcome sql.NullString
			err := tx.QueryRow(`SELECT e.event_id,(SELECT a.result FROM attempts a WHERE a.execution_id=e.id
				AND (json_extract(a.result,'$.summary') != '' OR json_array_length(a.result,'$.artifacts') > 0)
				ORDER BY a.number DESC LIMIT 1) FROM executions e WHERE e.id=?`, parent.ExecutionID).
				Scan(&parent.EventID, &outcome)
			if err != nil {
				return err
			}
			if outcome.Valid {
				var progress result
				if err := json.Unmarshal([]byte(outcome.String), &progress); err != nil {
					return err
				}
				parent.Summary, parent.Artifacts = progress.Summary, progress.Artifacts
			}
			cfg.Parent = &parent
		}
		e.Config = cfg
		raw, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return tx.QueryRow(`INSERT INTO events(id,config,next_at,hook_token_hash)
			VALUES(lower(hex(randomblob(16))),?,?,?) RETURNING id`, string(raw), next, cfg.Trigger.TokenHash).Scan(&e.ID)
	})
	return e, err
}

const eventSelect = `SELECT e.id,e.config,e.next_at,e.state,e.revision,e.consumed,m.scheduled_at,
	COALESCE(m.reason,''),e.hook_token_hash,e.file_epoch,
	COALESCE((SELECT reason FROM trigger_errors WHERE event_id=e.id AND revision=e.revision ORDER BY sequence DESC LIMIT 1),'')
	FROM events e LEFT JOIN missed_schedules m ON m.event_id=e.id AND m.scheduled_at=(
		SELECT max(scheduled_at) FROM missed_schedules WHERE event_id=e.id)`

func getEvent(db *sql.DB, id string) (event, error) {
	return scanEvent(db.QueryRow(eventSelect+` WHERE e.id=?`, id))
}

func listEvents(db *sql.DB) ([]event, error) {
	rows, err := db.Query(eventSelect + ` ORDER BY e.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []event{}
	for rows.Next() {
		item, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func scanEvent(row interface{ Scan(...any) error }) (event, error) {
	var e event
	var config string
	var state string
	var next, missed sql.NullString
	var hash string
	err := row.Scan(&e.ID, &config, &next, &state, &e.Revision, &e.consumed, &missed, &e.MissedReason, &hash, &e.fileEpoch, &e.TriggerError)
	if err != nil {
		return e, err
	}
	e.Config, err = storedConfig(config)
	if err != nil {
		return e, err
	}
	e.Config.Trigger.TokenHash = hash
	e.MissedAt, err = optionalTime(missed)
	if err != nil {
		return e, err
	}
	switch {
	case state != "enabled":
		e.Status = state
	case missed.Valid && e.consumed && e.Config.Mode == "once":
		e.Status = "missed"
	case next.Valid:
		e.Status = "scheduled"
		e.NextAt, err = optionalTime(next)
	case e.consumed:
		e.Status = "consumed"
	default:
		e.Status = "enabled"
	}
	return e, err
}

func manageEvent(db *sql.DB, id, action string, raw []byte, now time.Time) (event, error) {
	var updated event
	err := transact(db, func(tx *sql.Tx) error {
		e, err := scanEvent(tx.QueryRow(eventSelect+` WHERE e.id=?`, id))
		if err != nil {
			return err
		}
		conflict := func(message string) error { return &Problem{"conflict", message} }
		if e.Status == "canceled" {
			return conflict("event is canceled")
		}
		switch action {
		case "update":
			cfg, err := mergeConfig(raw, e.Config, true)
			if err != nil {
				return &Problem{"invalid_argument", err.Error()}
			}
			encoded, err := json.Marshal(cfg)
			if err != nil {
				return err
			}
			old, next := e.Config.Trigger, cfg.Trigger
			if !reflect.DeepEqual(old, next) {
				if e.consumed {
					return conflict("once event was already consumed")
				}
				if e.Status == "paused" {
					if cfg.Mode == "once" && !e.Config.Trigger.At.IsZero() && !e.Config.Trigger.At.After(now) {
						return conflict("once event already missed while paused")
					}
					if err := missSchedules(tx, now, "paused", `id=?`, id); err != nil {
						return err
					}
				}
				at, err := cfg.Trigger.next(now)
				if err != nil {
					return &Problem{"invalid_argument", err.Error()}
				}
				if !cfg.Trigger.At.IsZero() && !at.After(now) {
					return &Problem{"invalid_argument", "at must be in the future"}
				}
				resetCondition := old.Type != next.Type || old.Command != next.Command || !slices.Equal(old.Args, next.Args)
				resetFiles := (old.Type == "file" || next.Type == "file") &&
					(old.Type != next.Type || old.Directory != next.Directory || old.Glob != next.Glob)
				if _, err := tx.Exec(`UPDATE events SET next_at=?,hook_token_hash=?,file_epoch=file_epoch+?,
					condition_value=CASE WHEN ? THEN NULL ELSE condition_value END WHERE id=?`,
					cursorValue(at), next.TokenHash, resetFiles, resetCondition, id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`UPDATE events SET config=?,revision=revision+1 WHERE id=?`, string(encoded), id); err != nil {
				return err
			}
		case "pause":
			if e.Status != "scheduled" && e.Status != "enabled" {
				return conflict("only enabled events with future triggers can be paused")
			}
			if _, err := tx.Exec(`UPDATE events SET state='paused',revision=revision+1,file_epoch=file_epoch+? WHERE id=?`,
				e.Config.Trigger.Type == "file", id); err != nil {
				return err
			}
		case "resume":
			if e.Status != "paused" {
				return conflict("only paused events can be resumed")
			}
			if err := missSchedules(tx, now, "paused", `id=?`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE events SET state='enabled',revision=revision+1,file_epoch=file_epoch+? WHERE id=?`,
				e.Config.Trigger.Type == "file", id); err != nil {
				return err
			}
		case "cancel":
			if err := missSchedules(tx, now, "paused", `state='paused' AND id=?`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE events SET state='canceled',next_at=NULL,revision=revision+1 WHERE id=?`, id); err != nil {
				return err
			}
		}
		updated, err = scanEvent(tx.QueryRow(eventSelect+` WHERE e.id=?`, id))
		return err
	})
	return updated, err
}

const unverifiedReason = "subprocess_exit_unverified"

func bootID() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	// A change proves that every previous process is gone; an unavailable ID proves nothing.
	out, err := exec.Command("/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func recoverSchedules(db *sql.DB, startedAt time.Time, current string) error {
	return transact(db, func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT e.id,a.boot_id FROM executions e JOIN attempts a ON a.execution_id=e.id
			WHERE (e.status='running' OR e.unverified=1) AND a.finished_at IS NULL`)
		if err != nil {
			return err
		}
		type orphan struct{ id, boot string }
		var orphans []orphan
		for rows.Next() {
			var o orphan
			if err := rows.Scan(&o.id, &o.boot); err != nil {
				rows.Close()
				return err
			}
			orphans = append(orphans, o)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, o := range orphans {
			if current != "" && o.boot != "" && current != o.boot {
				if err := finishAttemptTx(tx, o.id, startedAt, result{Status: agent.Unknown, Reason: "interrupted_previous_boot"}, false); err != nil {
					return err
				}
				continue
			}
			// No PID is recorded or probed, including the window before the child starts.
			if _, err := tx.Exec(`UPDATE attempts SET result=? WHERE execution_id=? AND finished_at IS NULL`,
				encodeResult(result{Status: agent.Unknown, Reason: unverifiedReason}), o.id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE executions SET status='unknown',unverified=1 WHERE id=?`, o.id); err != nil {
				return err
			}
		}
		if err := missSchedules(tx, startedAt, "paused", `state='paused'`); err != nil {
			return err
		}
		return missSchedules(tx, startedAt, "stopped", `state='enabled'`)
	})
}

func cursorValue(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return dbTime(at)
}

func missSchedules(tx *sql.Tx, now time.Time, reason, predicate string, args ...any) error {
	return advanceSchedules(tx, now, reason, predicate, args...)
}

func registerDue(db *sql.DB, now time.Time) error {
	return advanceDue(db, now, time.Time{})
}

func advanceDue(db *sql.DB, now, missedThrough time.Time) error {
	return transact(db, func(tx *sql.Tx) error {
		if err := missSchedules(tx, now, "paused", `state='paused'`); err != nil {
			return err
		}
		if !missedThrough.IsZero() {
			if err := missSchedules(tx, missedThrough, "sleep", `state='enabled'`); err != nil || !missedThrough.Before(now) {
				return err
			}
		}
		return advanceSchedules(tx, now, "", `state='enabled'`)
	})
}

func advanceSchedules(tx *sql.Tx, now time.Time, reason, predicate string, args ...any) error {
	rows, err := tx.Query(`SELECT id,revision,next_at,config FROM events WHERE next_at <= ? AND `+
		predicate+` ORDER BY next_at,id`, append([]any{dbTime(now)}, args...)...)
	if err != nil {
		return err
	}
	type cursor struct {
		candidate
		raw string
	}
	var due []cursor
	for rows.Next() {
		var c cursor
		var at string
		if err := rows.Scan(&c.eventID, &c.revision, &at, &c.raw); err != nil {
			rows.Close()
			return err
		}
		c.at, err = time.Parse(dbTimeLayout, at)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, c)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range due {
		cfg, err := storedConfig(c.raw)
		if err != nil {
			return err
		}
		var next func(time.Time) time.Time
		if cfg.Trigger.Cron != "" {
			next, err = cfg.Trigger.cronSchedule()
			if err != nil {
				return err
			}
		}
		for !c.at.IsZero() && !c.at.After(now) {
			if reason == "" {
				c.sourceID = c.at.UTC().Format(time.RFC3339Nano)
				if _, _, err := registerCandidate(tx, c.candidate, now); err != nil {
					return err
				}
			} else if _, err := tx.Exec(`INSERT INTO missed_schedules(event_id,scheduled_at,reason) VALUES(?,?,?)
				ON CONFLICT(event_id,scheduled_at) DO NOTHING`, c.eventID, dbTime(c.at), reason); err != nil {
				return err
			}
			if next == nil {
				c.at = time.Time{}
			} else {
				c.at = next(c.at)
			}
		}
		if cfg.Trigger.Cron != "" || reason != "" {
			if _, err := tx.Exec(`UPDATE events SET next_at=?,consumed=? WHERE id=?`,
				cursorValue(c.at), cfg.Mode == "once", c.eventID); err != nil {
				return err
			}
		}
	}
	return nil
}

type candidate struct {
	eventID, sourceID string
	revision          int64
	at                time.Time
	context           json.RawMessage
}

// Source adapters own candidate validation and cursor advancement; this transaction owns eligibility and dedupe.
func registerCandidate(tx *sql.Tx, c candidate, now time.Time) (id string, duplicate bool, err error) {
	var raw, state string
	var revision int64
	var consumed bool
	if err = tx.QueryRow(`SELECT config,state,revision,consumed FROM events WHERE id=?`, c.eventID).
		Scan(&raw, &state, &revision, &consumed); err != nil {
		return
	}
	if revision != c.revision || state != "enabled" {
		return "", false, &Problem{"conflict", "event is disabled or the trigger revision is stale"}
	}
	cfg, err := storedConfig(raw)
	if err != nil {
		return "", false, err
	}
	query := `SELECT id FROM executions WHERE event_id=? AND source_id=?`
	args := []any{c.eventID, c.sourceID}
	if cfg.Mode == "once" && consumed {
		query, args = `SELECT id FROM executions WHERE event_id=?`, args[:1]
	} else if !cfg.DedupeAfterFinish {
		query += ` AND ` + active
	}
	err = tx.QueryRow(query+` ORDER BY rowid LIMIT 1`, args...).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err == nil, err
	}
	if cfg.Mode == "once" && consumed {
		return "", false, &Problem{"conflict", "once event was already consumed"}
	}
	var data any
	if len(c.context) > 0 {
		data = string(c.context)
	}
	err = tx.QueryRow(`INSERT INTO executions(id,event_id,snapshot,scheduled_at,registered_at,status,source_id,context)
		VALUES(lower(hex(randomblob(16))),?,?,?,?,'queued',?,?) RETURNING id`,
		c.eventID, raw, dbTime(c.at), dbTime(now), c.sourceID, data).Scan(&id)
	if err == nil && cfg.Mode == "once" {
		_, err = tx.Exec(`UPDATE events SET next_at=NULL,consumed=1 WHERE id=?`, c.eventID)
	}
	return id, false, err
}

type execution struct {
	ID           string     `json:"execution_id"`
	EventID      string     `json:"event_id"`
	Status       string     `json:"status"`
	ScheduledAt  time.Time  `json:"scheduled_at"`
	RegisteredAt time.Time  `json:"registered_at"`
	SourceID     string     `json:"source_id"`
	RetryAt      *time.Time `json:"retry_at,omitempty"`
	Unverified   bool       `json:"exit_unverified,omitempty"`
}

type triggerContext struct {
	Type        string          `json:"type"`
	ScheduledAt time.Time       `json:"scheduled_at"`
	Timezone    string          `json:"timezone"`
	SourceID    string          `json:"source_id"`
	Data        json.RawMessage `json:"data,omitempty"`
}

type result struct {
	Status    agent.Status `json:"status"`
	Summary   string       `json:"summary,omitempty"`
	Artifacts []string     `json:"artifacts"`
	Reason    string       `json:"reason,omitempty"`
}

type attempt struct {
	Number     int          `json:"number"`
	Status     agent.Status `json:"status"`
	StartedAt  time.Time    `json:"started_at"`
	FinishedAt *time.Time   `json:"finished_at"`
	Result     *result      `json:"result"`
}

type executionDetail struct {
	execution
	Snapshot      Config              `json:"snapshot"`
	Context       triggerContext      `json:"context"`
	Attempts      []attempt           `json:"attempts"`
	Result        *result             `json:"result"`
	Notifications []notificationState `json:"notifications,omitempty"`
}

type executionRow struct {
	execution
	at, registered string
	retry          sql.NullString
}

func (r *executionRow) dest() []any {
	return []any{&r.ID, &r.EventID, &r.Status, &r.at, &r.registered, &r.SourceID, &r.retry, &r.Unverified}
}

func (r *executionRow) parse() error {
	var err error
	r.ScheduledAt, err = time.Parse(dbTimeLayout, r.at)
	if err != nil {
		return err
	}
	r.RegisteredAt, err = time.Parse(dbTimeLayout, r.registered)
	if err != nil {
		return err
	}
	r.RetryAt, err = optionalTime(r.retry)
	return err
}

const executionCols = `e.id,e.event_id,e.status,e.scheduled_at,e.registered_at,e.source_id,e.retry_at,e.unverified`

func listExecutions(db *sql.DB, eventID string) ([]execution, error) {
	rows, err := db.Query(`SELECT `+executionCols+` FROM executions e
		WHERE ?='' OR e.event_id=? ORDER BY e.rowid`, eventID, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]execution, 0)
	for rows.Next() {
		var r executionRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, err
		}
		if err := r.parse(); err != nil {
			return nil, err
		}
		items = append(items, r.execution)
	}
	return items, rows.Err()
}

func getExecution(db *sql.DB, id string) (executionDetail, error) {
	detail := executionDetail{Attempts: []attempt{}}
	rows, err := db.Query(`SELECT `+executionCols+`,e.snapshot,e.context,
		a.number,a.started_at,a.finished_at,a.result FROM executions e
		LEFT JOIN attempts a ON a.execution_id=e.id WHERE e.id=? ORDER BY a.number`, id)
	if err != nil {
		return detail, err
	}
	defer rows.Close()
	for rows.Next() {
		var r executionRow
		var snapshot string
		var context, started, finished, outcome sql.NullString
		var number sql.NullInt64
		if err := rows.Scan(append(r.dest(), &snapshot, &context, &number, &started, &finished, &outcome)...); err != nil {
			return detail, err
		}
		if detail.ID == "" {
			if err := r.parse(); err != nil {
				return detail, err
			}
			detail.execution = r.execution
			detail.Snapshot, err = storedConfig(snapshot)
			if err != nil {
				return detail, err
			}
			detail.Context = triggerContext{detail.Snapshot.Trigger.Type, detail.ScheduledAt,
				detail.Snapshot.Trigger.Timezone, detail.SourceID, json.RawMessage(context.String)}
		}
		if !number.Valid {
			continue
		}
		start, err := time.Parse(dbTimeLayout, started.String)
		if err != nil {
			return detail, err
		}
		end, err := optionalTime(finished)
		if err != nil {
			return detail, err
		}
		a := attempt{Number: int(number.Int64), Status: "running", StartedAt: start, FinishedAt: end}
		if outcome.Valid {
			var res result
			if err := json.Unmarshal([]byte(outcome.String), &res); err != nil {
				return detail, err
			}
			a.Status, a.Result, detail.Result = res.Status, &res, &res
		}
		detail.Attempts = append(detail.Attempts, a)
	}
	if err := rows.Err(); err != nil {
		return detail, err
	}
	if detail.ID == "" {
		return detail, sql.ErrNoRows
	}
	if err := rows.Close(); err != nil {
		return detail, err
	}
	detail.Notifications, err = executionNotifications(db, id)
	return detail, err
}

func optionalTime(value sql.NullString) (*time.Time, error) {
	if !value.Valid {
		return nil, nil
	}
	at, err := time.Parse(dbTimeLayout, value.String)
	return &at, err
}

func beginAttempt(db *sql.DB, now time.Time, boot string) (string, error) {
	var id string
	err := transact(db, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT e.id FROM executions e
			WHERE (e.status='queued' OR (e.status='retry_wait' AND e.retry_at <= ?))
			AND (SELECT count(*) FROM executions WHERE status='running' OR unverified=1) < 2
			AND NOT EXISTS (SELECT 1 FROM executions WHERE event_id=e.event_id
			                AND rowid < e.rowid AND `+active+`)
			ORDER BY e.rowid LIMIT 1`, dbTime(now)).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE executions SET status='running',retry_at=NULL WHERE id=?`, id); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO attempts(execution_id,number,started_at,boot_id)
			SELECT ?,COALESCE(MAX(number),0)+1,?,? FROM attempts WHERE execution_id=?`, id, dbTime(now), boot, id)
		return err
	})
	return id, err
}

func finishAttempt(db *sql.DB, id string, now time.Time, out result) error {
	return transact(db, func(tx *sql.Tx) error { return finishAttemptTx(tx, id, now, out, false) })
}

func encodeResult(out result) string {
	if out.Artifacts == nil {
		out.Artifacts = []string{}
	}
	raw, _ := json.Marshal(out) // Result contains only strings and slices of strings.
	return string(raw)
}

func finishAttemptTx(tx *sql.Tx, id string, now time.Time, out result, requeue bool) error {
	var number int
	var raw string
	var stopped bool
	if err := tx.QueryRow(`SELECT a.number,e.snapshot,e.stop_requested FROM attempts a
		JOIN executions e ON a.execution_id=e.id WHERE e.id=? AND a.finished_at IS NULL`, id).
		Scan(&number, &raw, &stopped); err != nil {
		return err
	}
	cfg, err := storedConfig(raw)
	if err != nil {
		return err
	}
	if stopped {
		out.Status, out.Reason = agent.Canceled, "canceled"
	}
	status := string(out.Status)
	var retry any
	if requeue {
		status = "queued"
	} else if (out.Status == agent.Failed || out.Status == agent.Unknown) && number <= cfg.RetryCount {
		status = "retry_wait"
		retry = dbTime(now.Add(time.Duration(cfg.RetryIntervalSeconds) * time.Second))
	}
	if _, err := tx.Exec(`UPDATE attempts SET finished_at=?,result=? WHERE execution_id=? AND number=?`,
		dbTime(now), encodeResult(out), id, number); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE executions SET status=?,retry_at=?,unverified=0,stop_requested=0 WHERE id=?`, status, retry, id); err != nil {
		return err
	}
	if requeue {
		return nil
	}
	return enqueueNotification(tx, cfg, id, number, now, status, out)
}

func manageExecution(db *sql.DB, id string, now time.Time, resume, confirmed bool) error {
	return transact(db, func(tx *sql.Tx) error {
		var status string
		var unverified, stopped bool
		if err := tx.QueryRow(`SELECT status,unverified,stop_requested FROM executions WHERE id=?`, id).
			Scan(&status, &unverified, &stopped); err != nil {
			return err
		}
		if unverified {
			if !confirmed {
				return &Problem{"conflict", "old process exit is unverified; independently verify it exited, then use --confirm-exited"}
			}
			if resume && stopped {
				return &Problem{"conflict", "stop was already requested; confirm exit with execution stop"}
			}
			out := result{Status: agent.Unknown, Reason: "subprocess_exit_confirmed_by_operator"}
			if !resume {
				out = result{Status: agent.Canceled, Reason: "canceled_after_operator_confirmed_exit"}
			}
			// This marks when exit was confirmed, not the unknown actual exit time.
			return finishAttemptTx(tx, id, now, out, resume)
		}
		if confirmed {
			return &Problem{"conflict", "--confirm-exited applies only to an unverified attempt"}
		}
		if (resume && status != "needs_user") ||
			(!resume && status != "queued" && status != "retry_wait" && status != "needs_user") {
			return &Problem{"conflict", "execution cannot be changed in its current state"}
		}
		next := "canceled"
		if resume {
			next = "queued"
		}
		_, err := tx.Exec(`UPDATE executions SET status=?,retry_at=NULL WHERE id=?`, next, id)
		return err
	})
}
