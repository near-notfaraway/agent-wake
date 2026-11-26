package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Status string

const (
	Completed Status = "completed"
	Failed    Status = "failed"
	NeedsUser Status = "needs_user"
	Unknown   Status = "unknown"
	Canceled  Status = "canceled"
)

type Outcome struct {
	Status    Status
	Summary   string
	Artifacts []string
	Reason    string
}

type TRAE struct {
	Path string
	Args []string // Trusted exec options only; task content belongs in Run's prompt.
	Home string
}

const resultSchema = `{
  "type": "object",
  "properties": {
    "status": {"type":"string","enum":["completed","failed","needs_user"]},
    "summary": {"type":"string"},
    "artifacts": {"type":"array","items":{"type":"string"}}
  },
  "required": ["status","summary","artifacts"],
  "additionalProperties": false
}`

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

	args := append([]string{"exec", "--json"}, t.Args...)
	args = append(args, "--output-schema", schema, "-")
	cmd := exec.CommandContext(ctx, t.Path, args...)
	cmd.Dir = workdir
	if t.Home != "" {
		cmd.Env = append(cmd.Environ(), "TRAE_HOME="+t.Home)
	}
	stdout, stderr, err := runCommand(cmd, prompt)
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

func writeSchema(runner string) (string, Outcome) {
	schema, err := os.CreateTemp("", "agent-wake-"+runner+"-schema-*.json")
	if err != nil {
		return "", setupFailure(err, "schema_create_failed")
	}
	_, writeErr := schema.WriteString(resultSchema)
	if err := errors.Join(writeErr, schema.Close()); err != nil {
		os.Remove(schema.Name())
		return "", setupFailure(err, "schema_write_failed")
	}
	return schema.Name(), Outcome{}
}

func runCommand(cmd *exec.Cmd, prompt string) (*capture, *capture, error) {
	cmd.Stdin = strings.NewReader(prompt)
	stdout := &capture{limit: 8 << 20}
	stderr := &capture{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Give the direct child a chance to exit cleanly before Go forces it to stop.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 500 * time.Millisecond
	err := cmd.Run()
	return stdout, stderr, err
}

func outcome(status Status, reason string) Outcome {
	return Outcome{Status: status, Reason: reason}
}

func interruption(ctx context.Context) (Outcome, bool) {
	switch ctx.Err() {
	case context.Canceled:
		return outcome(Canceled, "canceled"), true
	case context.DeadlineExceeded:
		return outcome(Failed, "deadline_exceeded"), true
	default:
		return Outcome{}, false
	}
}

func setupFailure(err error, reason string) Outcome {
	if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return outcome(NeedsUser, reason)
	}
	return outcome(Failed, reason)
}

func permissionDenied(stderr []byte) bool {
	for _, line := range bytes.Split(stderr, []byte{'\n'}) {
		if string(bytes.TrimSpace(line)) == "Error: Permission denied (os error 13)" {
			return true
		}
	}
	return false
}

type capture struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capture) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := c.limit - c.buf.Len(); n > remaining {
		c.truncated = true
		p = p[:remaining]
	}
	_, _ = c.buf.Write(p)
	// Drain excess output so the child can exit without blocking on a full pipe.
	return n, nil
}

func scanEvents(data []byte, visit func([]byte) bool) bool {
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(nil, len(data)+1)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) != 0 && !visit(line) {
			return false
		}
	}
	return scan.Err() == nil
}

type turnEvents struct {
	terminal, message string
	sawError          bool
	errors            []string
}

func readEvents(data []byte) (turnEvents, bool) {
	var events turnEvents
	valid := scanEvents(data, func(line []byte) bool {
		var event struct {
			Type    string          `json:"type"`
			Message json.RawMessage `json:"message"`
			Error   json.RawMessage `json:"error"`
			Item    struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
		}
		if json.Unmarshal(line, &event) != nil || event.Type == "" {
			return false
		}
		switch event.Type {
		case "error":
			events.sawError = true
			var msg string
			if json.Unmarshal(event.Message, &msg) == nil {
				events.errors = append(events.errors, msg)
			}
		case "turn.completed", "turn.failed":
			if events.terminal != "" {
				return false
			}
			events.terminal = event.Type
			if event.Type == "turn.failed" {
				var failure struct{ Message string }
				if json.Unmarshal(event.Error, &failure) == nil {
					events.errors = append(events.errors, failure.Message)
				}
			}
		case "item.completed":
			if event.Item.Type == "agent_message" {
				if events.terminal != "" {
					return false
				}
				// Earlier agent messages may be progress updates; use the last one before the terminal event.
				events.message = event.Item.Text
			}
		}
		return true
	})
	return events, valid
}

func readResult(message, invalidReason string) Outcome {
	bad := outcome(Unknown, invalidReason)
	var result struct {
		Status    Status    `json:"status"`
		Summary   string    `json:"summary"`
		Artifacts []*string `json:"artifacts"`
	}
	dec := json.NewDecoder(strings.NewReader(message))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return bad
	}
	switch result.Status {
	case Completed, Failed, NeedsUser:
	default:
		return bad
	}
	if strings.TrimSpace(result.Summary) == "" || result.Artifacts == nil {
		return bad
	}
	artifacts := make([]string, 0, len(result.Artifacts))
	for _, entry := range result.Artifacts {
		if entry == nil {
			return bad
		}
		artifacts = append(artifacts, *entry)
	}
	return Outcome{Status: result.Status, Summary: result.Summary, Artifacts: artifacts}
}
