package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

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

// capture retains a bounded prefix of a subprocess stream.
type capture struct {
	buf       bytes.Buffer // Stream bytes retained so far.
	limit     int          // Maximum number of bytes to retain.
	truncated bool         // Whether the stream exceeded the limit.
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
