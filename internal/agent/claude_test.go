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

const claudeResult = `{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"completed","summary":"ok","artifacts":[]}}`

func TestClaudeRun(t *testing.T) {
	Convey("Claude accepts only a clean native success and structured_output", t, func() {
		Convey("invalid setup and canceled contexts never run", func() {
			for _, cfg := range []Claude{{Path: "relative"}, {Path: "/bin/false", ConfigDir: "relative"}, {Path: t.TempDir() + "/missing"}} {
				So(cfg.Run(context.Background(), t.TempDir(), "input").Status, ShouldEqual, NeedsUser)
			}
			So((Claude{Path: "/bin/false"}).Run(context.Background(), ".", "input").Status, ShouldEqual, NeedsUser)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			So((Claude{}).Run(ctx, "", "").Status, ShouldEqual, Canceled)
		})
		for _, tt := range []struct {
			name   string
			output string
			tail   string
			want   Status
		}{
			{"progress then result", emit(`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}`) + emit(claudeResult), "", Completed},
			{"structured task failure", emit(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"failed","summary":"fixture failed","artifacts":[]}}`), "", Failed},
			{"structured result missing", emit(`{"type":"result","subtype":"success","is_error":false,"result":"{\"status\":\"completed\",\"summary\":\"plain text\",\"artifacts\":[]}"}`), "", Failed},
			{"is_error missing", emit(`{"type":"result","subtype":"success","structured_output":{"status":"completed","summary":"ok","artifacts":[]}}`), "", Unknown},
			{"progress only", emit(`{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}`), "", Unknown},
			{"incomplete output cannot win", emit(claudeResult) + emit(`{"type":`), "", Unknown},
			{"duplicate terminal", emit(claudeResult) + emit(claudeResult), "", Unknown},
			{"native auth error even with success subtype", emit(`{"type":"assistant","error":"authentication_failed"}`) + emit(`{"type":"result","subtype":"success","is_error":true}`), "exit 1", NeedsUser},
			{"non-auth native error", emit(`{"type":"result","subtype":"success","is_error":true}`), "exit 1", Failed},
			{"native error subtype", emit(`{"type":"result","subtype":"error_during_execution","is_error":true}`), "", Failed},
			{"permission denial with no task result", emit(`{"type":"result","subtype":"success","is_error":false,"permission_denials":[{"tool_name":"Read"}]}`), "", NeedsUser},
			{"nonzero exit overrides successful result", emit(claudeResult), "exit 1", Failed},
			{"unrecognized native subtype", emit(`{"type":"result","subtype":"future_error","is_error":true}`), "", Unknown},
			{"permission denial with native failure", emit(`{"type":"result","subtype":"error_during_execution","is_error":true,"permission_denials":[{}]}`), "", NeedsUser},
			{"permission denial with nonzero native success", emit(`{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"completed","summary":"ok","artifacts":[]},"permission_denials":[{}]}`), "exit 1", NeedsUser},
			{"permission error on stderr", "", `printf '%s\n' 'Error: Permission denied (os error 13)' >&2; exit 1`, NeedsUser},
			{"unexpected signal", emit(claudeResult), "kill -TERM $$", Unknown},
		} {
			Convey(tt.name, func() {
				got := (Claude{Path: fixture(t, tt.output+tt.tail+"\n")}).Run(context.Background(), t.TempDir(), "fixture")
				So(got.Status, ShouldEqual, tt.want)
				if got.Reason != "" {
					So(got.Summary, ShouldBeEmpty)
				}
			})
		}
		Convey("uses a literal schema, scoped config directory and stdin", func() {
			dir, config := t.TempDir(), t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", "not-the-configured-directory")
			bin := fixture(t, `
[ "$#" -eq 6 ]
[ "$1 $2 $3 $4 $5" = '-p --output-format stream-json --verbose --json-schema' ]
printf '%s' "$6" > schema
printf '%s' "$CLAUDE_CONFIG_DIR" > config
cat > prompt
`+emit(claudeResult))
			got := (Claude{Path: bin, ConfigDir: config}).Run(context.Background(), dir, "--fixture $HOME\n")
			So(got.Status, ShouldEqual, Completed)
			for file, want := range map[string]string{"config": config, "schema": resultSchema} {
				raw, err := os.ReadFile(filepath.Join(dir, file))
				So(err, ShouldBeNil)
				So(string(raw), ShouldEqual, want)
			}
			raw, err := os.ReadFile(filepath.Join(dir, "prompt"))
			So(err, ShouldBeNil)
			So(string(raw), ShouldStartWith, "--fixture $HOME\n\n\n")
			So(string(raw), ShouldContainSubstring, "return only a JSON object")
			So(string(raw), ShouldContainSubstring, "non-empty summary")
			So(string(raw), ShouldEndWith, resultSchema)
		})
		Convey("cancellation and timeout override results and wait for the child", func() {
			for _, after := range []time.Duration{0, time.Second} {
				dir := t.TempDir()
				bin := fixture(t, `trap 'exit 0' TERM
`+emit(claudeResult)+`
printf '%s' "$$" > pid-next
mv pid-next pid
while :; do :; done
`)
				ctx, cancel := context.WithCancel(context.Background())
				want, reason := Canceled, "canceled"
				if after != 0 {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), after)
					want, reason = Failed, "deadline_exceeded"
				}
				defer cancel()
				exited := make(chan Outcome, 1)
				go func() { exited <- (Claude{Path: bin}).Run(ctx, dir, "fixture") }()
				var pid int
				for until := time.Now().Add(3 * time.Second); time.Now().Before(until) && pid == 0; {
					if raw, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
						pid, _ = strconv.Atoi(string(raw))
					}
					time.Sleep(5 * time.Millisecond)
				}
				So(pid, ShouldBeGreaterThan, 0)
				if after == 0 {
					cancel()
				}
				select {
				case got := <-exited:
					So(got, ShouldResemble, outcome(want, reason))
					So(errors.Is(syscall.Kill(pid, 0), syscall.ESRCH), ShouldBeTrue)
				case <-time.After(4 * time.Second):
					t.Fatal("adapter did not finish after interruption")
				}
			}
		})
	})
}
