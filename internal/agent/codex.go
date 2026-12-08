package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Codex configures the Codex CLI adapter.
type Codex struct {
	Path string   // Absolute path to the CLI executable.
	Home string   // Optional override for CODEX_HOME.
	Args []string // Validated event options for this attempt.
}

// Run invokes Codex and verifies the result from its terminal stream events.
func (c Codex) Run(ctx context.Context, workdir, prompt string) Outcome {
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if !filepath.IsAbs(c.Path) || !filepath.IsAbs(workdir) || (c.Home != "" && !filepath.IsAbs(c.Home)) {
		return outcome(NeedsUser, "absolute_paths_required")
	}
	schema, failure := writeSchema("codex")
	if schema == "" {
		return failure
	}
	defer os.Remove(schema)

	args := append([]string{"exec", "--json", "--skip-git-repo-check"}, c.Args...)
	args = append(args, "--output-schema", schema, "-")
	cmd := exec.CommandContext(ctx, c.Path, args...)
	cmd.Dir = workdir
	if c.Home != "" {
		cmd.Env = append(cmd.Environ(), "CODEX_HOME="+c.Home)
	}
	stdout, stderr, err := runCommand(cmd, prompt+resultInstructions)
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if cmd.ProcessState == nil {
		return setupFailure(err, "codex_start_failed")
	}
	if !cmd.ProcessState.Exited() {
		return outcome(Unknown, "codex_process_unverified")
	}
	if !cmd.ProcessState.Success() && codexStderrNeedsUser(stderr.buf.String()) {
		return outcome(NeedsUser, "codex_setup_required")
	}
	events, valid := readEvents(stdout.buf.Bytes())
	if stdout.truncated || !valid {
		return outcome(Unknown, "codex_terminal_unverified")
	}
	var result Outcome
	if events.terminal == "turn.completed" && cmd.ProcessState.Success() && err == nil {
		// Codex can emit a top-level error before recovering and completing the turn.
		result = readResult(events.message, "codex_result_invalid")
		if result.Reason == "" {
			return result
		}
	}
	for _, message := range events.errors {
		if codexUserError(message) {
			return outcome(NeedsUser, "codex_access_required")
		}
	}
	switch events.terminal {
	case "turn.failed":
		return outcome(Failed, "codex_turn_failed")
	case "turn.completed":
		if events.sawError {
			return outcome(Unknown, "codex_stream_error")
		}
		if !cmd.ProcessState.Success() {
			return outcome(Failed, "codex_nonzero_exit")
		}
		if err == nil {
			return result
		}
		return outcome(Unknown, "codex_process_unverified")
	default:
		if events.sawError {
			return outcome(Unknown, "codex_stream_error")
		}
		return outcome(Unknown, "codex_terminal_unverified")
	}
}

func codexUserError(message string) bool {
	return strings.HasPrefix(message, "unexpected status 401 Unauthorized:") ||
		strings.HasPrefix(message, "unexpected status 403 Forbidden:")
}

func codexStderrNeedsUser(stderr string) bool {
	if permissionDenied([]byte(stderr)) {
		return true
	}
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "Not inside a trusted directory and --skip-git-repo-check was not specified." ||
			(strings.HasPrefix(line, "Error: failed to initialize in-process app-server client:") &&
				(strings.Contains(line, "Permission denied (os error 13)") ||
					strings.Contains(line, "attempt to write a readonly database"))) {
			return true
		}
	}
	return false
}
