package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/mattn/go-sqlite3"
)

const schema = `
CREATE TABLE events (
  id TEXT PRIMARY KEY,
  config TEXT NOT NULL,
  next_at TEXT,
  state TEXT NOT NULL DEFAULT 'enabled',
  revision INTEGER NOT NULL DEFAULT 1,
  consumed INTEGER NOT NULL DEFAULT 0,
  hook_token_hash TEXT NOT NULL DEFAULT '',
  condition_value INTEGER,
  condition_sequence INTEGER NOT NULL DEFAULT 0,
  file_epoch INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE executions (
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
CREATE TABLE attempts (
  execution_id TEXT NOT NULL REFERENCES executions(id),
  number INTEGER NOT NULL,
  started_at TEXT NOT NULL,
  finished_at TEXT,
  result TEXT,
  boot_id TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(execution_id, number)
);
CREATE TABLE missed_schedules (
  event_id TEXT NOT NULL REFERENCES events(id),
  scheduled_at TEXT NOT NULL,
  reason TEXT NOT NULL,
  PRIMARY KEY(event_id, scheduled_at)
);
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
CREATE INDEX pending_schedule ON events(next_at) WHERE next_at IS NOT NULL;
CREATE INDEX execution_source ON executions(event_id,source_id);
CREATE UNIQUE INDEX active_source ON executions(event_id,source_id) WHERE ` + active + `;
CREATE INDEX pending_notification ON notifications(next_at) WHERE next_at IS NOT NULL;
CREATE INDEX latest_trigger_error ON trigger_errors(event_id,revision,sequence DESC);
CREATE INDEX pending_execution ON executions(sequence) WHERE status='queued' OR status='retry_wait';
CREATE INDEX active_execution_event ON executions(event_id,sequence) WHERE ` + active + `;
CREATE INDEX occupied_execution ON executions(sequence) WHERE status='running' OR unverified=1;
PRAGMA user_version=4;
`

const dbTimeLayout = "2006-01-02T15:04:05.000000000Z"

func dbTime(at time.Time) string { return at.UTC().Format(dbTimeLayout) }

// Store owns the SQLite connection and all durable wake state.
type Store struct {
	db *sql.DB // Serializes writes and keeps transactions on one connection.
}

// Open starts using an existing database file and initializes its schema when empty.
func Open(path string) (*Store, error) {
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
			_, err := tx.Exec(schema)
			return err
		case 4:
			return nil
		default:
			return fmt.Errorf("unsupported database schema %d; stop the service and rebuild wake.db", version)
		}
	}); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases the database connection.
func (s *Store) Close() error { return s.db.Close() }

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

// Recover settles interrupted attempts and marks schedules missed before startup.
func (s *Store) Recover(startedAt time.Time, current string) error {
	return transact(s.db, func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT e.id,a.boot_id FROM executions e JOIN attempts a ON a.execution_id=e.id
			WHERE (e.status='running' OR e.unverified=1) AND a.finished_at IS NULL`)
		if err != nil {
			return err
		}
		// orphan describes an unfinished attempt from a prior service process.
		type orphan struct {
			id   string // Execution ID of the unfinished attempt.
			boot string // System boot identity saved when the attempt started.
		}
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
				if err := finishAttemptTx(tx, o.id, startedAt, Result{Status: StatusUnknown, Reason: "interrupted_previous_boot"}, false); err != nil {
					return err
				}
				continue
			}
			// No PID is recorded or probed, including the window before the child starts.
			if _, err := tx.Exec(`UPDATE attempts SET result=? WHERE execution_id=? AND finished_at IS NULL`,
				encodeResult(Result{Status: StatusUnknown, Reason: unverifiedReason}), o.id); err != nil {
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

func optionalTime(value sql.NullString) (*time.Time, error) {
	if !value.Valid {
		return nil, nil
	}
	at, err := time.Parse(dbTimeLayout, value.String)
	return &at, err
}

// ErrNotFound reports that a requested record or pending item does not exist.
var ErrNotFound = sql.ErrNoRows

// Error describes a rejected state change or invalid input.
type Error struct {
	Code    string // Stable rejection code.
	Message string // Explanation safe to show to callers.
}

func (e *Error) Error() string { return e.Message }

// SQLiteCause returns SQLite error codes without exposing query or request data.
func SQLiteCause(err error) string {
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) {
		return ""
	}
	return fmt.Sprintf("sqlite code=%d extended=%d", sqliteErr.Code, sqliteErr.ExtendedCode)
}
