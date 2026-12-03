package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Config describes a task rule and the options saved with its executions.
type Config struct {
	Name                 string              `json:"name"`                          // Display name of the rule.
	Mode                 string              `json:"mode"`                          // Whether the rule is one-shot or recurring.
	Agent                string              `json:"agent"`                         // Adapter selected for the run.
	AgentArgs            []string            `json:"agent_args,omitempty"`          // Optional event-level CLI arguments.
	Instructions         string              `json:"instructions"`                  // Task supplied to the Agent.
	WorkDir              string              `json:"work_dir"`                      // Directory for checks and execution.
	Trigger              TriggerConfig       `json:"trigger"`                       // Source of eligible executions.
	TimeoutSeconds       int                 `json:"attempt_timeout_seconds"`       // Time limit for one attempt.
	RetryCount           int                 `json:"retry_count"`                   // Maximum additional attempts.
	RetryIntervalSeconds int                 `json:"retry_interval_seconds"`        // Delay before another attempt.
	DedupeAfterFinish    bool                `json:"dedupe_after_finish,omitempty"` // Whether finished executions still block duplicate deliveries.
	QueuePolicy          string              `json:"queue_policy,omitempty"`        // Keeps all triggers or only the latest never-started execution.
	Notification         *NotificationConfig `json:"notification,omitempty"`        // Optional delivery settings.
	ParentExecutionID    string              `json:"parent_execution_id,omitempty"` // Execution referenced by a follow-up rule.
	Parent               *ParentSnapshot     `json:"parent,omitempty"`              // Saved context for the follow-up run.
}

func Parse(data []byte) (Config, error) {
	return Merge(data, Default(), false)
}

func Default() Config {
	return Config{TimeoutSeconds: 1800, RetryCount: 3, RetryIntervalSeconds: 300, QueuePolicy: "all"}
}

// ParseStored applies defaults without revalidating paths or historical configurations.
func ParseStored(raw string) (Config, error) {
	cfg := Default()
	err := json.Unmarshal([]byte(raw), &cfg)
	return cfg, err
}

// Merge decodes and validates task input against defaults or an existing rule.
func Merge(data []byte, cfg Config, update bool) (Config, error) {
	if !utf8.Valid(data) {
		return cfg, fmt.Errorf("event must be UTF-8 JSON")
	}
	var trigger, notification json.RawMessage
	var workDir, parentID *string
	fields := map[string]any{
		"name": &cfg.Name, "agent": &cfg.Agent, "agent_args": &cfg.AgentArgs,
		"instructions": &cfg.Instructions, "work_dir": &workDir,
		"trigger": &trigger, "attempt_timeout_seconds": &cfg.TimeoutSeconds,
		"retry_count": &cfg.RetryCount, "retry_interval_seconds": &cfg.RetryIntervalSeconds,
		"queue_policy": &cfg.QueuePolicy,
		"notification": &notification,
	}
	if !update {
		fields["mode"] = &cfg.Mode
		fields["dedupe_after_finish"] = &cfg.DedupeAfterFinish
		fields["parent_execution_id"] = &parentID
	}
	if err := DecodeObject(data, fields); err != nil {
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
	case "trae", "codex", "claude", "doubao":
	default:
		return cfg, fmt.Errorf("expected agent trae, codex, claude or doubao")
	}
	if err := validateAgentArgs(cfg.Agent, cfg.AgentArgs); err != nil {
		return cfg, err
	}
	if cfg.Mode == "once" && cfg.DedupeAfterFinish {
		return cfg, fmt.Errorf("dedupe_after_finish applies only to repeat events")
	}
	if cfg.QueuePolicy != "all" && cfg.QueuePolicy != "latest" {
		return cfg, fmt.Errorf("queue_policy must be all or latest")
	}
	if cfg.QueuePolicy == "latest" && cfg.Mode != "repeat" {
		return cfg, fmt.Errorf("queue_policy latest applies only to repeat events")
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
		n, err := parseNotification(notification)
		if err != nil {
			return cfg, err
		}
		cfg.Notification = n
	}
	if update && trigger == nil {
		return cfg, nil
	}
	t, err := parseTrigger(trigger, cfg.Trigger, cfg.Mode)
	if err != nil {
		return cfg, fmt.Errorf("trigger: %w", err)
	}
	cfg.Trigger = t
	if t.Type == "system" && cfg.Mode == "repeat" && !cfg.DedupeAfterFinish {
		return cfg, fmt.Errorf("repeat system events require dedupe_after_finish: true")
	}
	return cfg, nil
}

// validateAgentArgs allows event options that preserve the runner's output and permission contract.
func validateAgentArgs(agent string, args []string) error {
	seen := make(map[string]bool)
	for i := 0; i < len(args); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		switch flag {
		case "--model":
			if !joined && i+1 < len(args) {
				i++
				value = args[i]
			}
			if strings.TrimSpace(value) == "" || strings.HasPrefix(value, "-") || strings.ContainsRune(value, 0) {
				return fmt.Errorf("agent_args: --model requires a model name")
			}
		case "--ephemeral":
			if agent != "trae" && agent != "codex" {
				return fmt.Errorf("agent_args: --ephemeral is supported only for trae and codex")
			}
			if joined {
				return fmt.Errorf("agent_args: --ephemeral takes no value")
			}
		case "--no-session-persistence":
			if agent != "claude" {
				return fmt.Errorf("agent_args: --no-session-persistence is supported only for claude")
			}
			if joined {
				return fmt.Errorf("agent_args: --no-session-persistence takes no value")
			}
		default:
			return fmt.Errorf("agent_args: unsupported CLI option for %s", agent)
		}
		if seen[flag] {
			return fmt.Errorf("agent_args: duplicate option %s", flag)
		}
		seen[flag] = true
	}
	return nil
}

// ParentSnapshot preserves the completed work available to a follow-up execution.
type ParentSnapshot struct {
	EventID     string   `json:"event_id"`            // Rule that produced the parent.
	ExecutionID string   `json:"execution_id"`        // Parent execution identifier.
	Summary     string   `json:"summary,omitempty"`   // Parent result summary.
	Artifacts   []string `json:"artifacts,omitempty"` // Artifact paths from the parent result.
}

// CommandConfig describes an external command used by a trigger or notification.
type CommandConfig struct {
	Command        string   `json:"command,omitempty"`         // Absolute executable path.
	Args           []string `json:"args,omitempty"`            // Arguments passed directly to the executable.
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"` // Deadline in seconds.
}

func (c CommandConfig) validate() error {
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

func positiveDuration(seconds int) bool {
	return seconds > 0 && uint64(seconds) <= uint64((1<<63-1)/time.Second)
}

// Each level is an exact allowlist: silently ignoring a key can change when or how work runs.
func DecodeObject(data []byte, fields map[string]any) error {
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
