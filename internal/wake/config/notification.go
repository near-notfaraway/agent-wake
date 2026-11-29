package config

import (
	"bytes"
	"fmt"
)

// NotificationConfig describes a command and the outcomes that enqueue it.
type NotificationConfig struct {
	CommandConfig          // Command that receives the notification payload.
	When          []string `json:"when,omitempty"` // Outcomes selected for delivery.
}

// parseNotification validates a delivery rule or disables it on explicit false.
func parseNotification(raw []byte) (*NotificationConfig, error) {
	if bytes.Equal(raw, []byte("false")) {
		return nil, nil
	}
	n := NotificationConfig{CommandConfig: CommandConfig{TimeoutSeconds: 30},
		When: []string{"completed", "failed", "unknown", "needs_user"}}
	if err := DecodeObject(raw, map[string]any{
		"command": &n.Command, "args": &n.Args, "timeout_seconds": &n.TimeoutSeconds, "when": &n.When,
	}); err != nil {
		return nil, fmt.Errorf("notification: %w", err)
	}
	if err := n.validate(); err != nil {
		return nil, fmt.Errorf("notification: %w", err)
	}
	for _, when := range n.When {
		switch when {
		case "completed", "failed", "unknown", "needs_user", "canceled":
		default:
			return nil, fmt.Errorf("invalid notification timing %q", when)
		}
	}
	if len(n.When) == 0 {
		return nil, fmt.Errorf("notification.when cannot be empty")
	}
	return &n, nil
}
