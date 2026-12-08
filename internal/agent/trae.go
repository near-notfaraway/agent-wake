package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
)

// TRAE configures the TRAE CLI adapter.
type TRAE struct {
	Path string   // Absolute path to the CLI executable.
	Home string   // Optional override for TRAE_HOME.
	Args []string // Validated event options for this attempt.
}

// Run executes one TRAE attempt. A completed turn can still report a failed task.
func (t TRAE) Run(ctx context.Context, workdir, prompt string) Outcome {
	if out, interrupted := interruption(ctx); interrupted {
		return out
	}
	if !filepath.IsAbs(t.Path) || !filepath.IsAbs(workdir) || (t.Home != "" && !filepath.IsAbs(t.Home)) {
		return outcome(NeedsUser, "absolute_paths_required")
	}

	schema, failure := writeSchema("trae")
	if schema == "" {
		return failure
	}
	defer os.Remove(schema)

	args := append([]string{"exec", "--json", "--skip-git-repo-check"}, t.Args...)
	args = append(args, "--output-schema", schema, "-")
	cmd := exec.CommandContext(ctx, t.Path, args...)
	cmd.Dir = workdir
	if t.Home != "" {
		cmd.Env = append(cmd.Environ(), "TRAE_HOME="+t.Home)
	}
	stdout, stderr, err := runCommand(cmd, prompt+resultInstructions)
	// Cancellation takes precedence even if the child already printed a result.
	if out, interrupted := interruption(ctx); interrupted {
		return out
	}
	if cmd.ProcessState == nil {
		return setupFailure(err, "trae_start_failed")
	}
	events, valid := readEvents(stdout.buf.Bytes())
	if (err != nil || (valid && events.terminal == "turn.failed")) && permissionDenied(stderr.buf.Bytes()) {
		return outcome(NeedsUser, "trae_permission_denied")
	}
	// A valid-looking prefix cannot establish the outcome of an incomplete stream.
	if stdout.truncated || !valid || events.terminal == "" || (events.sawError && events.terminal == "turn.completed") {
		return outcome(Unknown, "trae_terminal_unverified")
	}
	if events.terminal == "turn.failed" {
		return outcome(Failed, "trae_turn_failed")
	}
	if err != nil {
		if cmd.ProcessState.Exited() && !cmd.ProcessState.Success() {
			return outcome(Failed, "trae_nonzero_exit")
		}
		return outcome(Unknown, "trae_process_unverified")
	}
	return readResult(events.message, "trae_result_invalid")
}
