package wake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"agent-wake/internal/wake/command"
	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
)

// The sole sender runs after commit. A crash after sending can replay this same ID.
func sendNotification(ctx context.Context, db *store.Store, now time.Time) error {
	start := time.Now()
	n, err := db.NextNotification(ctx, now)
	if errors.Is(err, store.ErrNotFound) || ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg config.CommandConfig
	if err := json.Unmarshal([]byte(n.Command), &cfg); err != nil {
		return err
	}
	err = command.Run(ctx, cfg, n.WorkDir, bytes.NewReader(n.Payload), nil)
	if ctx.Err() != nil && err != nil {
		return nil // Leave the pending send intact for restart.
	}
	var next time.Time
	status := "sent"
	if err != nil {
		logInternalError("notification command", err)
		status = "failed"
		if n.Attempts < 3 {
			status, next = "retry_wait", now.Add(time.Since(start)+5*time.Minute)
		}
	}
	return db.RecordNotificationSend(n.ID, status, next, err)
}

func (s *service) watchNotifications(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := sendNotification(ctx, s.store, time.Now()); err != nil {
			// Outbox storage errors must not interrupt Agents or lose pending notifications.
			logInternalError("notification outbox", err)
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
