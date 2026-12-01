package agent

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Doubao configures the Doubao CLI adapter.
type Doubao struct {
	Path string   // Absolute path to the executable.
	Args []string // Validated event options for this attempt.
}

// Run executes one Doubao task and verifies both the CLI and task results.
func (d Doubao) Run(ctx context.Context, workdir, prompt string) Outcome {
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if !filepath.IsAbs(d.Path) || !filepath.IsAbs(workdir) {
		return outcome(NeedsUser, "absolute_paths_required")
	}
	prompt += "\n\nWhen the task ends, return only a JSON object matching this schema, without Markdown:\n" + resultSchema
	if len(prompt) > 1<<20 || !utf8.ValidString(prompt) || utf8.RuneCountInString(prompt) > 262144 {
		return outcome(NeedsUser, "doubao_prompt_invalid")
	}

	args := make([]string, 0, len(d.Args)+4)
	for _, arg := range d.Args {
		if model, joined := strings.CutPrefix(arg, "--model="); joined {
			args = append(args, "--model", model)
		} else {
			args = append(args, arg)
		}
	}
	args = append(args, "--output-format", "json", "-p", "-")
	cmd := exec.CommandContext(ctx, d.Path, args...)
	cmd.Dir = workdir
	stdout, _, err := runCommand(cmd, prompt)
	if out, stopped := interruption(ctx); stopped {
		return out
	}
	if cmd.ProcessState == nil {
		return setupFailure(err, "doubao_start_failed")
	}
	if !cmd.ProcessState.Exited() {
		return outcome(Unknown, "doubao_process_unverified")
	}
	if stdout.truncated {
		return outcome(Unknown, "doubao_terminal_unverified")
	}
	var terminal struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		IsError *bool  `json:"is_error"`
		Result  struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(stdout.buf.Bytes(), &terminal) != nil || terminal.Type != "result" || terminal.IsError == nil {
		return outcome(Unknown, "doubao_terminal_unverified")
	}
	if *terminal.IsError && terminal.Subtype != "" && terminal.Subtype != "success" {
		return outcome(Failed, "doubao_result_error")
	}
	if err != nil || *terminal.IsError || terminal.Subtype != "success" {
		return outcome(Unknown, "doubao_terminal_unverified")
	}
	if terminal.Result.Type != "text" {
		return outcome(Unknown, "doubao_result_invalid")
	}
	return readResult(terminal.Result.Content, "doubao_result_invalid")
}
