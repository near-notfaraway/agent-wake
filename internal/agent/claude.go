package agent

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
)

// Claude configures the Claude Code CLI adapter.
type Claude struct {
	Path      string   // Absolute path to the CLI executable.
	ConfigDir string   // Optional override for CLAUDE_CONFIG_DIR.
	Args      []string // Validated event options for this attempt.
}

// Run invokes Claude Code and verifies its terminal result.
func (c Claude) Run(ctx context.Context, workdir, prompt string) Outcome {
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if !filepath.IsAbs(c.Path) || !filepath.IsAbs(workdir) || (c.ConfigDir != "" && !filepath.IsAbs(c.ConfigDir)) {
		return outcome(NeedsUser, "absolute_paths_required")
	}
	args := append([]string{"-p", "--output-format", "stream-json", "--verbose", "--json-schema", resultSchema}, c.Args...)
	cmd := exec.CommandContext(ctx, c.Path, args...)
	cmd.Dir = workdir
	if c.ConfigDir != "" {
		cmd.Env = append(cmd.Environ(), "CLAUDE_CONFIG_DIR="+c.ConfigDir)
	}
	stdout, stderr, err := runCommand(cmd, prompt+resultInstructions)
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if cmd.ProcessState == nil {
		return setupFailure(err, "claude_start_failed")
	}
	if !cmd.ProcessState.Exited() {
		return outcome(Unknown, "claude_process_unverified")
	}
	if !cmd.ProcessState.Success() && permissionDenied(stderr.buf.Bytes()) {
		return outcome(NeedsUser, "claude_permission_denied")
	}

	type event struct {
		Type              string            `json:"type"`
		Subtype           string            `json:"subtype"`
		Error             string            `json:"error"`
		IsError           *bool             `json:"is_error"`
		StructuredOutput  json.RawMessage   `json:"structured_output"`
		PermissionDenials []json.RawMessage `json:"permission_denials"`
	}
	var terminal *event
	authFailure := false
	valid := !stdout.truncated && scanEvents(stdout.buf.Bytes(), func(line []byte) bool {
		var e event
		if json.Unmarshal(line, &e) != nil || e.Type == "" {
			return false
		}
		switch e.Type {
		case "assistant":
			authFailure = authFailure || e.Error == "authentication_failed"
		case "result":
			if terminal != nil {
				return false
			}
			terminal = &e
		}
		return true
	})
	if !valid {
		return outcome(Unknown, "claude_terminal_unverified")
	}
	if authFailure {
		return outcome(NeedsUser, "claude_authentication_required")
	}
	if terminal == nil || terminal.IsError == nil {
		return outcome(Unknown, "claude_terminal_unverified")
	}
	denied := len(terminal.PermissionDenials) > 0
	if *terminal.IsError || terminal.Subtype != "success" {
		if denied {
			return outcome(NeedsUser, "claude_permission_denied")
		}
		switch terminal.Subtype {
		case "success", "error_during_execution", "error_max_turns", "error_max_budget_usd", "error_max_structured_output_retries":
			return outcome(Failed, "claude_result_error")
		default:
			return outcome(Unknown, "claude_terminal_unverified")
		}
	}
	if !cmd.ProcessState.Success() {
		if denied {
			return outcome(NeedsUser, "claude_permission_denied")
		}
		return outcome(Failed, "claude_nonzero_exit")
	}
	if err != nil {
		return outcome(Unknown, "claude_process_unverified")
	}
	result := readResult(string(terminal.StructuredOutput), "claude_result_invalid")
	if result.Reason != "" && denied {
		return outcome(NeedsUser, "claude_permission_denied")
	}
	return result
}
