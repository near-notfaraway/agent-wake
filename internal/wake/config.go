package wake

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
)

const MaxEventBytes = 64 << 10

type Config struct {
	Name                 string              `json:"name"`
	Mode                 string              `json:"mode"`
	Agent                string              `json:"agent"`
	Instructions         string              `json:"instructions"`
	WorkDir              string              `json:"work_dir"`
	Trigger              Schedule            `json:"trigger"`
	TimeoutSeconds       int                 `json:"attempt_timeout_seconds"`
	RetryCount           int                 `json:"retry_count"`
	RetryIntervalSeconds int                 `json:"retry_interval_seconds"`
	DedupeAfterFinish    bool                `json:"dedupe_after_finish,omitempty"`
	Notification         *notificationConfig `json:"notification,omitempty"`
	ParentExecutionID    string              `json:"parent_execution_id,omitempty"`
	Parent               *parentSnapshot     `json:"parent,omitempty"`
}

type Schedule struct {
	Type      string    `json:"type"`
	At        time.Time `json:"at"`
	Timezone  string    `json:"timezone,omitempty"`
	Cron      string    `json:"cron,omitempty"`
	Directory string    `json:"directory,omitempty"`
	Glob      string    `json:"glob,omitempty"`
	commandConfig
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	TokenHash       string `json:"-"`
}

type commandConfig struct {
	Command        string   `json:"command,omitempty"`
	Args           []string `json:"args,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

type notificationConfig struct {
	commandConfig
	When []string `json:"when,omitempty"`
}

type parentSnapshot struct {
	EventID     string   `json:"event_id"`
	ExecutionID string   `json:"execution_id"`
	Summary     string   `json:"summary,omitempty"`
	Artifacts   []string `json:"artifacts,omitempty"`
}

func parseConfig(data []byte) (Config, error) {
	return mergeConfig(data, defaultConfig(), false)
}

func defaultConfig() Config {
	return Config{TimeoutSeconds: 1800, RetryCount: 3, RetryIntervalSeconds: 300}
}

func storedConfig(raw string) (Config, error) {
	cfg := defaultConfig()
	err := json.Unmarshal([]byte(raw), &cfg)
	return cfg, err
}

func mergeConfig(data []byte, cfg Config, update bool) (Config, error) {
	if !utf8.Valid(data) {
		return cfg, fmt.Errorf("event must be UTF-8 JSON")
	}
	var trigger, notification json.RawMessage
	var workDir, parentID *string
	fields := map[string]any{
		"name": &cfg.Name, "agent": &cfg.Agent,
		"instructions": &cfg.Instructions, "work_dir": &workDir,
		"trigger": &trigger, "attempt_timeout_seconds": &cfg.TimeoutSeconds,
		"retry_count": &cfg.RetryCount, "retry_interval_seconds": &cfg.RetryIntervalSeconds,
		"notification": &notification,
	}
	if !update {
		fields["mode"] = &cfg.Mode
		fields["dedupe_after_finish"] = &cfg.DedupeAfterFinish
		fields["parent_execution_id"] = &parentID
	}
	if err := decodeObject(data, fields); err != nil {
		return cfg, err
	}
	if parentID != nil {
		if strings.TrimSpace(*parentID) == "" {
			return cfg, fmt.Errorf("parent_execution_id must be nonempty")
		}
		cfg.ParentExecutionID = *parentID
	}
	if strings.TrimSpace(cfg.Name) == "" || strings.TrimSpace(cfg.Instructions) == "" {
		return cfg, fmt.Errorf("name and instructions must be nonempty strings")
	}
	if cfg.Mode != "once" && cfg.Mode != "repeat" {
		return cfg, fmt.Errorf("expected mode once or repeat")
	}
	switch cfg.Agent {
	case "trae", "codex", "claude":
	default:
		return cfg, fmt.Errorf("expected agent trae, codex or claude")
	}
	if cfg.Mode == "once" && cfg.DedupeAfterFinish {
		return cfg, fmt.Errorf("dedupe_after_finish applies only to repeat events")
	}
	if workDir != nil || !update {
		if workDir != nil {
			cfg.WorkDir = *workDir
		}
		if !filepath.IsAbs(cfg.WorkDir) {
			return cfg, fmt.Errorf("work_dir must be an absolute directory")
		}
		if info, err := os.Stat(cfg.WorkDir); err != nil || !info.IsDir() {
			return cfg, fmt.Errorf("work_dir must be an accessible directory")
		}
	}
	if !positiveDuration(cfg.TimeoutSeconds) {
		return cfg, fmt.Errorf("attempt_timeout_seconds must be a positive duration in seconds")
	}
	if cfg.RetryCount < 0 {
		return cfg, fmt.Errorf("retry_count must be nonnegative")
	}
	if !positiveDuration(cfg.RetryIntervalSeconds) {
		return cfg, fmt.Errorf("retry_interval_seconds must be a positive duration in seconds")
	}
	if notification != nil {
		if bytes.Equal(notification, []byte("false")) {
			cfg.Notification = nil
		} else {
			n := notificationConfig{commandConfig: commandConfig{TimeoutSeconds: 30},
				When: []string{"completed", "failed", "unknown", "needs_user"}}
			if err := decodeObject(notification, map[string]any{
				"command": &n.Command, "args": &n.Args, "timeout_seconds": &n.TimeoutSeconds, "when": &n.When,
			}); err != nil {
				return cfg, fmt.Errorf("notification: %w", err)
			}
			if err := n.validate(); err != nil {
				return cfg, fmt.Errorf("notification: %w", err)
			}
			for _, when := range n.When {
				switch when {
				case "completed", "failed", "unknown", "needs_user", "canceled":
				default:
					return cfg, fmt.Errorf("invalid notification timing %q", when)
				}
			}
			if len(n.When) == 0 {
				return cfg, fmt.Errorf("notification.when cannot be empty")
			}
			cfg.Notification = &n
		}
	}
	if update && trigger == nil {
		return cfg, nil
	}
	t, err := parseTrigger(trigger, cfg.Trigger, cfg.Mode)
	if err != nil {
		return cfg, fmt.Errorf("trigger: %w", err)
	}
	cfg.Trigger = t
	return cfg, nil
}

func (c commandConfig) validate() error {
	if !filepath.IsAbs(c.Command) || strings.ContainsRune(c.Command, 0) {
		return fmt.Errorf("command must be an absolute path")
	}
	for _, arg := range c.Args {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("args cannot contain NUL")
		}
	}
	if !positiveDuration(c.TimeoutSeconds) {
		return fmt.Errorf("timeout_seconds must be a positive duration in seconds")
	}
	return nil
}

func parseTrigger(raw []byte, t Schedule, mode string) (Schedule, error) {
	// Read the discriminator before applying the exact per-source allowlist.
	var kind struct{ Type *string }
	if err := json.Unmarshal(raw, &kind); err != nil {
		return t, fmt.Errorf("expected a trigger object")
	}
	if kind.Type != nil && *kind.Type != t.Type {
		t = Schedule{Type: *kind.Type}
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
	case "condition", "script":
		if t.IntervalSeconds == 0 {
			t.IntervalSeconds, t.TimeoutSeconds = 300, 30
		}
		fields["command"], fields["args"] = &t.Command, &t.Args
		fields["interval_seconds"], fields["timeout_seconds"] = &t.IntervalSeconds, &t.TimeoutSeconds
	default:
		return t, fmt.Errorf("expected schedule, file, webhook, condition or script")
	}
	if err := decodeObject(raw, fields); err != nil {
		return t, err
	}
	switch t.Type {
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
		_, err = t.cronSchedule()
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
			t.TokenHash = hashToken(*token)
		}
		if t.TokenHash == "" {
			return t, fmt.Errorf("token is required")
		}
	case "condition", "script":
		if !positiveDuration(t.IntervalSeconds) {
			return t, fmt.Errorf("interval_seconds must be a positive duration in seconds")
		}
		return t, t.commandConfig.validate()
	}
	return t, nil
}

var bearerToken = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

func hashToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func (s Schedule) cronSchedule() (func(time.Time) time.Time, error) {
	fields := strings.Fields(s.Cron)
	if len(fields) != 5 || strings.ContainsAny(fields[0], "=@") {
		return nil, fmt.Errorf("cron must have five fields without a timezone prefix")
	}
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		return nil, err
	}
	schedule, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).
		Parse("CRON_TZ=" + s.Timezone + " " + strings.Join(fields, " "))
	if err != nil {
		return nil, err
	}
	// robfig treats Local as the input's location; persisted cursors are UTC.
	return func(at time.Time) time.Time {
		local := at.In(loc)
		next := schedule.Next(local)
		if next.IsZero() {
			// robfig stops after year+5; consecutive leap days can be eight years apart.
			next = schedule.Next(time.Date(local.Year()+5, 1, 1, 0, 0, 0, 0, loc).Add(-time.Second))
		}
		return next.UTC()
	}, nil
}

func (s Schedule) next(now time.Time) (time.Time, error) {
	if s.Cron == "" {
		return s.At, nil
	}
	schedule, err := s.cronSchedule()
	if err != nil {
		return time.Time{}, err
	}
	at := schedule(now)
	if at.IsZero() {
		return at, fmt.Errorf("cron has no matching calendar time")
	}
	return at, nil
}

func positiveDuration(seconds int) bool {
	return seconds > 0 && uint64(seconds) <= uint64((1<<63-1)/time.Second)
}

// Each level is an exact allowlist: silently ignoring a key can change when or how work runs.
func decodeObject(data []byte, fields map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return fmt.Errorf("expected a JSON object")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return fmt.Errorf("invalid JSON object")
		}
		name := key.(string)
		dst, ok := fields[name]
		if !ok {
			return fmt.Errorf("unknown, unsupported, or duplicate field %q", name)
		}
		delete(fields, name)
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || decodeValue(value, dst) != nil {
			return fmt.Errorf("invalid value for %q", name)
		}
	}
	if _, err := d.Token(); err != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}

func decodeValue(value json.RawMessage, dst any) error {
	if args, ok := dst.(*[]string); ok {
		var items []*string
		if err := json.Unmarshal(value, &items); err != nil {
			return err
		}
		*args = make([]string, 0, len(items))
		for _, item := range items {
			if item == nil {
				return fmt.Errorf("expected a string")
			}
			*args = append(*args, *item)
		}
		return nil
	}
	return json.Unmarshal(value, dst)
}

var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)?$`)

func scheduleTime(s string, loc *time.Location) (time.Time, error) {
	parts := timestamp.FindStringSubmatch(s)
	if parts == nil {
		return time.Time{}, fmt.Errorf("at must be an RFC3339 timestamp or a local date and time")
	}
	if parts[2] != "" {
		at, err := time.Parse(time.RFC3339Nano, s)
		if err != nil || at.UTC().Year() < 1 || at.UTC().Year() > 9999 {
			return time.Time{}, fmt.Errorf("invalid timestamp in at")
		}
		return at.UTC(), nil
	}
	const localLayout = "2006-01-02T15:04:05"
	wall, err := time.Parse(localLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid local time in at")
	}
	// A wall time can name zero or two instants at a DST transition. Require an offset for ambiguity.
	var match time.Time
	for probe, end := wall.Add(-48*time.Hour), wall.Add(48*time.Hour); !probe.After(end); {
		local := probe.In(loc)
		_, offset := local.Zone()
		candidate := wall.Add(-time.Duration(offset) * time.Second)
		_, actual := candidate.In(loc).Zone()
		if offset == actual {
			if !match.IsZero() && !match.Equal(candidate) {
				return time.Time{}, fmt.Errorf("ambiguous local time in at; supply an explicit offset")
			}
			match = candidate
		}
		_, next := local.ZoneBounds()
		if next.IsZero() || !next.After(probe) {
			break
		}
		probe = next
	}
	if match.IsZero() || match.Year() < 1 || match.Year() > 9999 {
		return time.Time{}, fmt.Errorf("local time in at does not exist")
	}
	return match, nil
}
