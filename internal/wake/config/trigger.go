package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agent-wake/internal/wake/schedule"
)

// TriggerConfig contains the settings for a rule's selected trigger source.
type TriggerConfig struct {
	Type            string    `json:"type"`                // Kind of trigger.
	At              time.Time `json:"at"`                  // Scheduled instant for a one-shot rule.
	Timezone        string    `json:"timezone,omitempty"`  // Zone used to interpret its schedule.
	Cron            string    `json:"cron,omitempty"`      // Recurring schedule expression.
	Directory       string    `json:"directory,omitempty"` // Directory observed by a file rule.
	Glob            string    `json:"glob,omitempty"`      // File name filter within that directory.
	CommandConfig             // Command used by condition and script rules.
	IntervalSeconds int       `json:"interval_seconds,omitempty"` // Delay between command checks.
	TokenHash       string    `json:"-"`                          // Digest of the webhook credential.
	SystemTrigger             // Identity and delivery policy for system rules.
}

// parseTrigger merges and validates only the fields allowed for the selected source.
func parseTrigger(raw []byte, t TriggerConfig, mode string) (TriggerConfig, error) {
	var kind struct{ Type *string }
	if err := json.Unmarshal(raw, &kind); err != nil {
		return t, fmt.Errorf("expected a trigger object")
	}
	if kind.Type != nil && *kind.Type != t.Type {
		t = TriggerConfig{Type: *kind.Type}
	}
	fields := map[string]any{"type": &t.Type}
	var at, zone, token *string
	switch t.Type {
	case "schedule":
		fields["at"], fields["cron"], fields["timezone"] = &at, &t.Cron, &zone
	case "file":
		fields["directory"], fields["glob"] = &t.Directory, &t.Glob
	case "webhook":
		fields["token"] = &token
	case "system":
		fields["event"], fields["bundle_id"], fields["executable"] = &t.Event, &t.BundleID, &t.Executable
		fields["dedupe"], fields["on_start"], fields["timezone"] = &t.Dedupe, &t.OnStart, &zone
	case "condition", "script":
		if t.IntervalSeconds == 0 {
			t.IntervalSeconds, t.TimeoutSeconds = 300, 30
		}
		fields["command"], fields["args"] = &t.Command, &t.Args
		fields["interval_seconds"], fields["timeout_seconds"] = &t.IntervalSeconds, &t.TimeoutSeconds
	default:
		return t, fmt.Errorf("expected schedule, file, webhook, condition, script or system")
	}
	if err := DecodeObject(raw, fields); err != nil {
		return t, err
	}
	switch t.Type {
	case "system":
		if zone != nil {
			if *zone == "" || *zone == "Local" {
				return t, fmt.Errorf("timezone must be an IANA time zone")
			}
			t.Timezone = *zone
		}
		return t, t.SystemTrigger.validate(t.Timezone)
	case "schedule":
		if zone != nil {
			if *zone == "" || *zone == "Local" {
				return t, fmt.Errorf("timezone must be an IANA time zone")
			}
			t.Timezone = *zone
		}
		if t.Timezone == "" {
			t.Timezone = "Local"
		}
		loc, err := time.LoadLocation(t.Timezone)
		if err != nil {
			return t, fmt.Errorf("timezone must be an IANA time zone")
		}
		if at != nil {
			t.At, err = scheduleTime(*at, loc)
			if err != nil {
				return t, err
			}
		}
		if mode == "once" && !t.At.IsZero() && t.Cron == "" {
			return t, nil
		}
		if mode != "repeat" || !t.At.IsZero() {
			return t, fmt.Errorf("schedule requires at for once or cron for repeat")
		}
		_, err = schedule.ParseCron(t.Cron, t.Timezone)
		return t, err
	case "file":
		info, err := os.Stat(t.Directory)
		if !filepath.IsAbs(t.Directory) || err != nil || !info.IsDir() {
			return t, fmt.Errorf("directory must be an accessible absolute directory")
		}
		if _, err := filepath.Match(t.Glob, ""); err != nil || t.Glob == "" || strings.ContainsAny(t.Glob, "/\x00") {
			return t, fmt.Errorf("glob must match names directly within directory")
		}
	case "webhook":
		if token != nil {
			if !bearerToken.MatchString(*token) || len(*token) > 1024 {
				return t, fmt.Errorf("token must be a nonempty Bearer token of up to 1024 bytes")
			}
			t.TokenHash = HashToken(*token)
		}
		if t.TokenHash == "" {
			return t, fmt.Errorf("token is required")
		}
	case "condition", "script":
		if !positiveDuration(t.IntervalSeconds) {
			return t, fmt.Errorf("interval_seconds must be a positive duration in seconds")
		}
		return t, t.CommandConfig.validate()
	}
	return t, nil
}

var bearerToken = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

func HashToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}
