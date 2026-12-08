package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

const (
	okMessage = `{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"completed\",\"summary\":\"ok\",\"artifacts\":[\"report\"]}"}}`
	done      = `{"type":"turn.completed"}`
	turnError = `{"type":"turn.failed"}`
)

func fixture(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake trae")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func emit(line string) string { return "printf '%s\\n' '" + line + "'\n" }

func TestTRAERun(t *testing.T) {
	Convey("TRAE runs a configured attempt and classifies its outcome", t, func() {
		Convey("Preserves task input and appends the final result contract", func() { checkTRAEInvocation(t) })
		Convey("Classifies terminal events and structured results", func() { checkTRAEResults(t) })
		Convey("Rejects truncated output", func() { checkTRAERejectsTruncatedOutput(t) })
		Convey("Rejects invalid configuration", func() { checkTRAEInvalidConfig(t) })
		Convey("Waits for interrupted processes to exit", func() { checkTRAEInterruptionWaits(t) })
	})
}

func checkTRAEInvocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TRAE_HOME", t.TempDir())
	bin := fixture(t, `
[ "$#" -eq 8 ]
[ "$1 $2 $3 $4 $5 $6 $8" = 'exec --json --skip-git-repo-check --model=fixture --ephemeral --output-schema -' ]
[ "$PWD" = "$TRAE_HOME/work" ]
[ "$(stat -c %a "$7" 2>/dev/null || stat -f %Lp "$7")" = 600 ]
test -s "$7"
printf '%s' "$7" > schema-path
cat > received
`+emit(okMessage)+emit(done))
	workdir := filepath.Join(home, "work")
	if err := os.Mkdir(workdir, 0700); err != nil {
		t.Fatal(err)
	}
	prompt := "--example\nliteral $HOME and 'quotes'\n\n"
	out := (TRAE{Path: bin, Args: []string{"--model=fixture", "--ephemeral"}, Home: home}).Run(context.Background(), workdir, prompt)
	if out.Status != Completed || out.Summary != "ok" || len(out.Artifacts) != 1 || out.Artifacts[0] != "report" {
		t.Fatalf("unexpected outcome: %s (%s)", out.Status, out.Reason)
	}
	got, err := os.ReadFile(filepath.Join(workdir, "received"))
	So(err, ShouldBeNil)
	So(string(got), ShouldStartWith, prompt+"\n\n")
	So(string(got), ShouldContainSubstring, "return only a JSON object")
	So(string(got), ShouldContainSubstring, "non-empty summary")
	So(string(got), ShouldEndWith, resultSchema)
	assertSchemaRemoved(t, workdir)

	bin = fixture(t, `
[ "$#" -eq 6 ]
[ "$3" = --skip-git-repo-check ]
`+emit(okMessage)+emit(done))
	out = (TRAE{Path: bin}).Run(context.Background(), workdir, prompt)
	So(out.Status, ShouldEqual, Completed)
}

func assertSchemaRemoved(t *testing.T, workdir string) {
	t.Helper()
	path, err := os.ReadFile(filepath.Join(workdir, "schema-path"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(string(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("schema still present or could not verify removal")
	}
}

func checkTRAEResults(t *testing.T) {
	message := func(result string) string {
		return `{"type":"item.completed","item":{"type":"agent_message","text":` + strconv.Quote(result) + `}}`
	}
	tests := []struct {
		name   string
		output string
		end    string
		want   Status
	}{
		{"business failure", emit(message(`{"status":"failed","summary":"fixture","artifacts":[]}`)) + emit(done), "", Failed},
		{"needs user", emit(message(`{"status":"needs_user","summary":"fixture","artifacts":[]}`)) + emit(done), "", NeedsUser},
		{"native failure", emit(okMessage) + emit(turnError), "exit 1", Failed},
		{"nonzero with success terminal", emit(okMessage) + emit(done), "exit 1", Failed},
		{"nonzero without terminal", emit(okMessage), "exit 1", Unknown},
		{"interruption", emit(okMessage), "kill -TERM $$", Unknown},
		{"recognizable permission error", "", `printf '%s\n' 'Error: Permission denied (os error 13)' >&2; exit 1`, NeedsUser},
		{"unrecognized auth-looking prose", "", `printf '%s\n' 'maybe authentication or permission?' >&2; exit 1`, Unknown},
		{"missing terminal", emit(okMessage), "", Unknown},
		{"missing result", emit(done), "", Failed},
		{"error event contradicts success", emit(okMessage) + emit(`{"type":"error"}`) + emit(done), "", Unknown},
		{"malformed result", emit(message(`not JSON`)) + emit(done), "", Failed},
		{"malformed event", emit(okMessage) + emit(`broken`) + emit(done), "", Unknown},
		{"message after terminal", emit(done) + emit(okMessage), "", Unknown},
		{"conflicting terminal", emit(okMessage) + emit(done) + emit(turnError), "", Unknown},
		{"unknown status", emit(message(`{"status":"other","summary":"x","artifacts":[]}`)) + emit(done), "", Failed},
		{"empty summary", emit(message(`{"status":"completed","summary":" ","artifacts":[]}`)) + emit(done), "", Failed},
		{"null artifacts", emit(message(`{"status":"completed","summary":"x","artifacts":null}`)) + emit(done), "", Failed},
		{"null artifact element", emit(message(`{"status":"completed","summary":"x","artifacts":[null]}`)) + emit(done), "", Failed},
		{"extra result field", emit(message(`{"status":"completed","summary":"x","artifacts":[],"extra":true}`)) + emit(done), "", Failed},
		{"last message wins", emit(okMessage) + emit(message(`not JSON`)) + emit(done), "", Failed},
		{"progress and forward-compatible events", emit(message(`working`)) + emit(`{"type":"future.event"}`) + emit(okMessage) + emit(done), "", Completed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := fixture(t, tt.output+tt.end+"\n")
			result := (TRAE{Path: bin}).Run(context.Background(), t.TempDir(), "prompt")
			if result.Status != tt.want {
				t.Fatalf("status = %s (%s), want %s", result.Status, result.Reason, tt.want)
			}
			if result.Reason != "" && (result.Summary != "" || result.Artifacts != nil) {
				t.Fatal("adapter error exposed a task payload")
			}
		})
	}
}

func checkTRAERejectsTruncatedOutput(t *testing.T) {
	bin := fixture(t, emit(okMessage)+emit(done)+`dd if=/dev/zero bs=1048576 count=9 2>/dev/null | tr '\000' ' '`)
	if got := (TRAE{Path: bin}).Run(context.Background(), t.TempDir(), "prompt"); got.Status != Unknown {
		t.Fatalf("oversize output: status = %s, want unknown", got.Status)
	}
}

func checkTRAEInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	for _, cfg := range []TRAE{
		{Path: "traecli"}, {Path: filepath.Join(dir, "missing")},
		{Path: "/bin/false", Home: "relative"},
	} {
		if got := cfg.Run(context.Background(), dir, "prompt"); got.Status != NeedsUser {
			t.Fatalf("status = %s, want needs_user", got.Status)
		}
	}
	if got := (TRAE{Path: "/bin/false"}).Run(context.Background(), ".", "prompt"); got.Status != NeedsUser {
		t.Fatalf("relative workdir: status = %s, want needs_user", got.Status)
	}
}

func checkTRAEInterruptionWaits(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name, want := "cancel", Canceled
		if deadline {
			name, want = "deadline", Failed
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			trap := `trap 'printf stopped > stopped; exit 0' TERM`
			if deadline {
				trap = `trap '' TERM`
			}
			bin := fixture(t, trap+`
printf '%s' "$5" > schema-path
`+emit(okMessage)+emit(done)+`
printf '%s' "$$" > pid-next
mv pid-next pid
while :; do :; done
`)
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 800*time.Millisecond)
			}
			defer cancel()
			result := make(chan Outcome, 1)
			go func() { result <- (TRAE{Path: bin}).Run(ctx, dir, "prompt") }()
			pidFile := filepath.Join(dir, "pid")
			var pid int
			for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
				if b, err := os.ReadFile(pidFile); err == nil {
					pid, _ = strconv.Atoi(string(b))
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if pid <= 0 {
				t.Fatal("fixture did not start")
			}
			if !deadline {
				cancel()
			}
			select {
			case got := <-result:
				if got.Status != want || got.Summary != "" {
					t.Fatalf("interruption: got %s (%s), want %s without task summary", got.Status, got.Reason, want)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("adapter did not return after interruption")
			}
			if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				t.Fatal("adapter returned before the process exited and was reaped")
			}
			if !deadline {
				if _, err := os.Stat(filepath.Join(dir, "stopped")); err != nil {
					t.Fatal("fixture did not receive SIGTERM")
				}
			}
			assertSchemaRemoved(t, dir)
		})
	}
}
