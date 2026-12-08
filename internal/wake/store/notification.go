package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"agent-wake/internal/wake/config"
)

// NotificationState reports delivery progress for one Agent attempt.
type NotificationState struct {
	ID       string     `json:"notification_id"`      // Stable ID across delivery retries.
	Attempt  int        `json:"attempt_number"`       // Agent attempt that produced the notification.
	Attempts int        `json:"send_attempts"`        // Number of delivery attempts.
	Status   string     `json:"status"`               // Current delivery state.
	NextAt   *time.Time `json:"next_at,omitempty"`    // Earliest next send time.
	Error    string     `json:"last_error,omitempty"` // Last command failure, if any.
}

// enqueueNotification saves a selected outcome in the existing attempt transaction.
func enqueueNotification(tx *sql.Tx, cfg config.Config, executionID string, number int, now time.Time, status string, out Result) error {
	if cfg.Notification == nil || !slices.Contains(cfg.Notification.When, status) {
		return nil
	}
	var payload struct {
		NotificationID string   `json:"notification_id"`
		EventID        string   `json:"event_id"`
		ExecutionID    string   `json:"execution_id"`
		Status         string   `json:"status"`
		Summary        string   `json:"summary"`
		Artifacts      []string `json:"artifacts"`
	}
	if err := tx.QueryRow(`SELECT lower(hex(randomblob(16))),event_id FROM executions WHERE id=?`, executionID).
		Scan(&payload.NotificationID, &payload.EventID); err != nil {
		return err
	}
	payload.ExecutionID, payload.Status, payload.Summary, payload.Artifacts = executionID, status, out.Summary, out.Artifacts
	if payload.Summary == "" && (status == "failed" || status == "unknown") {
		payload.Summary = fmt.Sprintf("Agent execution %s after %d attempt(s).", status, number)
		if out.Reason != "" {
			payload.Summary += " Reason: " + out.Reason
		}
	}
	if payload.Artifacts == nil {
		payload.Artifacts = []string{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	command, err := json.Marshal(cfg.Notification.CommandConfig)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO notifications(id,execution_id,attempt_number,payload,command,work_dir,next_at)
		VALUES(?,?,?,?,?,?,?)`, payload.NotificationID, executionID, number, string(raw), string(command), cfg.WorkDir, dbTime(now))
	return err
}

// executionNotifications reads the outbox history of an execution.
func executionNotifications(ctx context.Context, db *sql.DB, id string) ([]NotificationState, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,attempt_number,attempts,status,next_at,COALESCE(last_error,'')
		FROM notifications WHERE execution_id=? ORDER BY attempt_number`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states []NotificationState
	for rows.Next() {
		var n NotificationState
		var next sql.NullString
		if err := rows.Scan(&n.ID, &n.Attempt, &n.Attempts, &n.Status, &next, &n.Error); err != nil {
			return nil, err
		}
		n.NextAt, err = optionalTime(next)
		if err != nil {
			return nil, err
		}
		states = append(states, n)
	}
	return states, rows.Err()
}

// PendingNotification carries the saved inputs for an external notification command.
type PendingNotification struct {
	ID       string // Stable ID shared by every send attempt.
	Command  string // Serialized command configuration.
	WorkDir  string // Directory in which the command runs.
	Payload  []byte // JSON sent to the command on stdin.
	Attempts int    // Number of previous sends.
}

// NextNotification returns the oldest eligible delivery.
func (s *Store) NextNotification(ctx context.Context, now time.Time) (PendingNotification, error) {
	var n PendingNotification
	err := s.db.QueryRowContext(ctx, `SELECT id,payload,command,work_dir,attempts FROM notifications
		WHERE next_at<=? ORDER BY next_at,rowid LIMIT 1`, dbTime(now)).
		Scan(&n.ID, &n.Payload, &n.Command, &n.WorkDir, &n.Attempts)
	return n, err
}

// RecordNotificationSend persists the outcome and the next send time, if any.
func (s *Store) RecordNotificationSend(id, status string, next time.Time, lastError error) error {
	var reason any
	if lastError != nil {
		reason = lastError.Error()
	}
	_, err := s.db.Exec(`UPDATE notifications SET attempts=attempts+1,status=?,next_at=?,last_error=? WHERE id=?`,
		status, cursorValue(next), reason, id)
	return err
}
