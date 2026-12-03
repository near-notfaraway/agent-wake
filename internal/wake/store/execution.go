package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"agent-wake/internal/wake/config"
)

const active = `(status IN ('queued','running','retry_wait','needs_user') OR unverified=1)`

const unverifiedReason = "subprocess_exit_unverified"

// ExecutionSlots is the shared limit for live or unverified Agent attempts.
const ExecutionSlots = 2

// candidate carries one trigger observation into the registration transaction.
type candidate struct {
	eventID  string          // Rule that produced the observation.
	sourceID string          // Deduplication key within the rule.
	revision int64           // Rule version seen by the observer.
	at       time.Time       // Time the source became eligible.
	context  json.RawMessage // Optional source payload.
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
		return "", false, &Error{"conflict", "event is disabled or the trigger revision is stale"}
	}
	cfg, err := config.ParseStored(raw)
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
		return "", false, &Error{"conflict", "once event was already consumed"}
	}
	if cfg.QueuePolicy == "latest" {
		// Never replace work that may have produced external effects or still owns a process.
		if _, err = tx.Exec(`UPDATE executions SET status='superseded'
			WHERE event_id=? AND status='queued' AND unverified=0
			AND NOT EXISTS (SELECT 1 FROM attempts WHERE execution_id=executions.id)`, c.eventID); err != nil {
			return "", false, err
		}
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

// Execution summarizes a saved unit of Agent work.
type Execution struct {
	ID           string      `json:"execution_id"`              // Stable execution ID.
	EventID      string      `json:"event_id"`                  // Rule that produced the work.
	Status       string      `json:"status"`                    // Current execution state.
	ScheduledAt  time.Time   `json:"scheduled_at"`              // Time the trigger became eligible.
	RegisteredAt time.Time   `json:"registered_at"`             // Time the execution was recorded.
	SourceID     string      `json:"source_id"`                 // Trigger deduplication key.
	RetryAt      *time.Time  `json:"retry_at,omitempty"`        // Earliest time for the next attempt.
	Unverified   bool        `json:"exit_unverified,omitempty"` // Whether the last process exit is unverified.
	Queue        *QueueState `json:"queue,omitempty"`           // Live waiting time and dispatch blocker.
}

// QueueState explains why a pending execution has not started its next attempt.
type QueueState struct {
	WaitingSeconds       int64  `json:"waiting_seconds"`                   // Time waiting since registration or the previous attempt ended.
	Reason               string `json:"reason"`                            // Current blocker, or ready when eligible for dispatch.
	BlockedByExecutionID string `json:"blocked_by_execution_id,omitempty"` // Earlier execution of the same event, when it blocks dispatch.
}

// TriggerContext preserves the trigger details supplied to the Agent.
type TriggerContext struct {
	Type        string          `json:"type"`           // Trigger kind.
	ScheduledAt time.Time       `json:"scheduled_at"`   // Time the trigger became eligible.
	Timezone    string          `json:"timezone"`       // Zone configured on the rule.
	SourceID    string          `json:"source_id"`      // Source deduplication key.
	Data        json.RawMessage `json:"data,omitempty"` // Optional source payload.
}

// AttemptStatus is the persisted state of an attempt.
type AttemptStatus string

const (
	StatusRunning   AttemptStatus = "running"
	StatusCompleted AttemptStatus = "completed"
	StatusFailed    AttemptStatus = "failed"
	StatusNeedsUser AttemptStatus = "needs_user"
	StatusUnknown   AttemptStatus = "unknown"
	StatusCanceled  AttemptStatus = "canceled"
)

// Result is the recorded outcome of one attempt.
type Result struct {
	Status    AttemptStatus `json:"status"`            // Outcome category.
	Summary   string        `json:"summary,omitempty"` // Agent summary.
	Artifacts []string      `json:"artifacts"`         // Paths reported by the Agent.
	Reason    string        `json:"reason,omitempty"`  // Explanation for the outcome.
}

// Attempt records one reservation and, once known, its outcome.
type Attempt struct {
	Number     int           `json:"number"`      // Sequence within the execution.
	Status     AttemptStatus `json:"status"`      // Running state or recorded outcome.
	StartedAt  time.Time     `json:"started_at"`  // Time the slot was reserved.
	FinishedAt *time.Time    `json:"finished_at"` // Time the attempt was closed.
	Result     *Result       `json:"result"`      // Outcome when one has been recorded.
}

// ExecutionDetail adds the immutable inputs and recorded history.
type ExecutionDetail struct {
	Execution                         // Execution summary.
	Snapshot      config.Config       `json:"snapshot"`                // Rule configuration at registration.
	Context       TriggerContext      `json:"context"`                 // Source details at registration.
	Attempts      []Attempt           `json:"attempts"`                // Attempts in sequence order.
	Result        *Result             `json:"result"`                  // Latest recorded attempt result.
	Notifications []NotificationState `json:"notifications,omitempty"` // Outbox delivery state.
}

// executionRow holds SQL timestamp values before parsing them.
type executionRow struct {
	Execution                   // Parsed summary.
	at           string         // Stored trigger timestamp.
	registered   string         // Stored registration timestamp.
	retry        sql.NullString // Optional stored retry timestamp.
	waiting      sql.NullString // Start of the current wait, only for pending executions.
	blockerID    string         // Oldest active predecessor of the same event.
	blockerState string         // Predecessor state, including an unverified exit.
	occupied     int            // Live or unverified attempts across all events.
}

func (r *executionRow) dest() []any {
	return []any{&r.ID, &r.EventID, &r.Status, &r.at, &r.registered, &r.SourceID, &r.retry, &r.Unverified,
		&r.waiting, &r.blockerID, &r.blockerState, &r.occupied}
}

// parse decodes saved timestamps and explains eligibility using the query's state snapshot.
func (r *executionRow) parse(now time.Time) error {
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
	if err != nil || !r.waiting.Valid {
		return err
	}
	since, err := optionalTime(r.waiting)
	if err != nil {
		return err
	}
	r.Queue = &QueueState{WaitingSeconds: max(0, int64(now.Sub(*since)/time.Second)), Reason: "ready"}
	switch {
	case r.blockerID != "":
		r.Queue.Reason, r.Queue.BlockedByExecutionID = "event_"+r.blockerState, r.blockerID
	case r.RetryAt != nil && r.RetryAt.After(now):
		r.Queue.Reason = "retry_delay"
	case r.occupied >= ExecutionSlots:
		r.Queue.Reason = "slots_full"
	}
	return nil
}

const executionCols = `e.id,e.event_id,e.status,e.scheduled_at,e.registered_at,e.source_id,e.retry_at,e.unverified,
	CASE WHEN e.status IN ('queued','retry_wait') THEN COALESCE(
		(SELECT finished_at FROM attempts WHERE execution_id=e.id ORDER BY number DESC LIMIT 1),e.registered_at) END,
	COALESCE(b.id,''),CASE WHEN b.unverified=1 THEN 'exit_unverified' ELSE COALESCE(b.status,'') END,
	CASE WHEN e.status IN ('queued','retry_wait') THEN
		(SELECT count(*) FROM executions WHERE status='running' OR unverified=1) ELSE 0 END`

const executionFrom = ` FROM executions e LEFT JOIN executions b ON e.status IN ('queued','retry_wait')
	AND b.sequence=(SELECT sequence FROM executions WHERE event_id=e.event_id AND sequence < e.sequence
		AND ` + active + ` ORDER BY sequence LIMIT 1)`

// ListExecutions reads work in registration order, optionally for a single rule.
func (s *Store) ListExecutions(ctx context.Context, eventID string) ([]Execution, error) {
	now := time.Now()
	query := `SELECT ` + executionCols + executionFrom
	var args []any
	if eventID != "" {
		query += ` WHERE e.event_id=?`
		args = append(args, eventID)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY e.rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Execution, 0)
	for rows.Next() {
		var r executionRow
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, err
		}
		if err := r.parse(now); err != nil {
			return nil, err
		}
		items = append(items, r.Execution)
	}
	return items, rows.Err()
}

// GetExecution reads a work item together with its attempt and notification history.
func (s *Store) GetExecution(ctx context.Context, id string) (ExecutionDetail, error) {
	detail := ExecutionDetail{Attempts: []Attempt{}}
	now := time.Now()
	rows, err := s.db.QueryContext(ctx, `SELECT `+executionCols+`,e.snapshot,e.context,
		a.number,a.started_at,a.finished_at,a.result`+executionFrom+`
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
			if err := r.parse(now); err != nil {
				return detail, err
			}
			detail.Execution = r.Execution
			detail.Snapshot, err = config.ParseStored(snapshot)
			if err != nil {
				return detail, err
			}
			detail.Context = TriggerContext{detail.Snapshot.Trigger.Type, detail.ScheduledAt,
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
		a := Attempt{Number: int(number.Int64), Status: StatusRunning, StartedAt: start, FinishedAt: end}
		if outcome.Valid {
			var res Result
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
	detail.Notifications, err = executionNotifications(ctx, s.db, id)
	return detail, err
}

// BeginAttempt reserves the next eligible execution and records its attempt.
func (s *Store) BeginAttempt(now time.Time, boot string) (string, error) {
	var id string
	err := transact(s.db, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT e.id FROM executions e
			WHERE (e.status='queued' OR e.status='retry_wait') AND (e.status='queued' OR e.retry_at <= ?)
			AND (SELECT count(*) FROM executions WHERE status='running' OR unverified=1) < ?
			AND NOT EXISTS (SELECT 1 FROM executions WHERE event_id=e.event_id
			                AND sequence < e.sequence AND `+active+`)
			ORDER BY e.sequence LIMIT 1`, dbTime(now), ExecutionSlots).Scan(&id)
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

// FinishAttempt commits the outcome and any resulting notification together.
func (s *Store) FinishAttempt(id string, now time.Time, out Result) error {
	return transact(s.db, func(tx *sql.Tx) error { return finishAttemptTx(tx, id, now, out, false) })
}

func encodeResult(out Result) string {
	if out.Artifacts == nil {
		out.Artifacts = []string{}
	}
	raw, _ := json.Marshal(out) // Result contains only strings and slices of strings.
	return string(raw)
}

// finishAttemptTx settles the attempt and applies its retry and notification policy.
func finishAttemptTx(tx *sql.Tx, id string, now time.Time, out Result, requeue bool) error {
	var number int
	var raw string
	var stopped bool
	if err := tx.QueryRow(`SELECT a.number,e.snapshot,e.stop_requested FROM attempts a
		JOIN executions e ON a.execution_id=e.id WHERE e.id=? AND a.finished_at IS NULL`, id).
		Scan(&number, &raw, &stopped); err != nil {
		return err
	}
	cfg, err := config.ParseStored(raw)
	if err != nil {
		return err
	}
	if stopped {
		out.Status, out.Reason = StatusCanceled, "canceled"
	}
	status := string(out.Status)
	var retry any
	if requeue {
		status = "queued"
	} else if (out.Status == StatusFailed || out.Status == StatusUnknown) && number <= cfg.RetryCount {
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

// ManageExecution stops or resumes an execution without an in-process runner.
func (s *Store) ManageExecution(id string, now time.Time, resume, confirmed bool) error {
	return transact(s.db, func(tx *sql.Tx) error {
		var status string
		var unverified, stopped bool
		if err := tx.QueryRow(`SELECT status,unverified,stop_requested FROM executions WHERE id=?`, id).
			Scan(&status, &unverified, &stopped); err != nil {
			return err
		}
		if unverified {
			if !confirmed {
				return &Error{"conflict", "old process exit is unverified; independently verify it exited, then use --confirm-exited"}
			}
			if resume && stopped {
				return &Error{"conflict", "stop was already requested; confirm exit with execution stop"}
			}
			out := Result{Status: StatusUnknown, Reason: "subprocess_exit_confirmed_by_operator"}
			if !resume {
				out = Result{Status: StatusCanceled, Reason: "canceled_after_operator_confirmed_exit"}
			}
			// This marks when exit was confirmed, not the unknown actual exit time.
			return finishAttemptTx(tx, id, now, out, resume)
		}
		if confirmed {
			return &Error{"conflict", "--confirm-exited applies only to an unverified attempt"}
		}
		if (resume && status != "needs_user") ||
			(!resume && status != "queued" && status != "retry_wait" && status != "needs_user") {
			return &Error{"conflict", "execution cannot be changed in its current state"}
		}
		next := "canceled"
		if resume {
			next = "queued"
		}
		_, err := tx.Exec(`UPDATE executions SET status=?,retry_at=NULL WHERE id=?`, next, id)
		return err
	})
}

// RegisterTrigger atomically deduplicates and records one trigger delivery.
func (s *Store) RegisterTrigger(eventID, source string, revision int64, at, now time.Time, data json.RawMessage) (id string, duplicate bool, err error) {
	err = transact(s.db, func(tx *sql.Tx) error {
		var err error
		id, duplicate, err = registerCandidate(tx, candidate{eventID, source, revision, at, data}, now)
		return err
	})
	return
}

// RequestStop records cancellation intent before the service signals the process.
func (s *Store) RequestStop(id string) error {
	_, err := s.db.Exec(`UPDATE executions SET stop_requested=1 WHERE id=?`, id)
	return err
}
