package wake

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

type notificationState struct {
	ID       string     `json:"notification_id"`
	Attempt  int        `json:"attempt_number"`
	Attempts int        `json:"send_attempts"`
	Status   string     `json:"status"`
	NextAt   *time.Time `json:"next_at,omitempty"`
	Error    string     `json:"last_error,omitempty"`
}

func enqueueNotification(tx *sql.Tx, cfg Config, executionID string, number int, now time.Time, status string, out result) error {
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
	if payload.Artifacts == nil {
		payload.Artifacts = []string{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	command, err := json.Marshal(cfg.Notification.commandConfig)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO notifications(id,execution_id,attempt_number,payload,command,work_dir,next_at)
		VALUES(?,?,?,?,?,?,?)`, payload.NotificationID, executionID, number, string(raw), string(command), cfg.WorkDir, dbTime(now))
	return err
}

func executionNotifications(db *sql.DB, id string) ([]notificationState, error) {
	rows, err := db.Query(`SELECT id,attempt_number,attempts,status,next_at,COALESCE(last_error,'')
		FROM notifications WHERE execution_id=? ORDER BY attempt_number`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var states []notificationState
	for rows.Next() {
		var n notificationState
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

// The sole sender runs after commit. A crash after sending can replay this same ID.
func sendNotification(ctx context.Context, db *sql.DB, now time.Time) error {
	start := time.Now()
	var id, command, workDir string
	var payload []byte
	var attempts int
	err := db.QueryRow(`SELECT id,payload,command,work_dir,attempts FROM notifications
		WHERE next_at<=? ORDER BY next_at,rowid LIMIT 1`, dbTime(now)).
		Scan(&id, &payload, &command, &workDir, &attempts)
	if errors.Is(err, sql.ErrNoRows) || ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg commandConfig
	if err := json.Unmarshal([]byte(command), &cfg); err != nil {
		return err
	}
	err = runCommand(ctx, cfg, workDir, bytes.NewReader(payload), nil)
	if ctx.Err() != nil && err != nil {
		return nil // Leave the pending send intact for restart.
	}
	var next, lastError any
	status := "sent"
	if err != nil {
		status, lastError = "failed", err.Error()
		if attempts < 3 {
			status, next = "retry_wait", dbTime(now.Add(time.Since(start)+5*time.Minute))
		}
	}
	_, err = db.Exec(`UPDATE notifications SET attempts=attempts+1,status=?,next_at=?,last_error=? WHERE id=?`,
		status, next, lastError, id)
	return err
}

func (s *service) watchNotifications(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := sendNotification(ctx, s.db, time.Now()); err != nil {
			// Outbox storage errors must not interrupt Agents or lose pending notifications.
			fmt.Fprintln(os.Stderr, "notification outbox:", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Minute):
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
