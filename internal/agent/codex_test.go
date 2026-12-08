package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCodexRun(t *testing.T) {
	Convey("Codex distinguishes its event stream from the task result", t, func() {
		Convey("invalid paths and an already canceled context never start a child", func() {
			for _, cfg := range []Codex{{Path: "relative"}, {Path: "/bin/false", Home: "relative"}, {Path: t.TempDir() + "/missing"}} {
				So(cfg.Run(context.Background(), t.TempDir(), "input").Status, ShouldEqual, NeedsUser)
			}
			So((Codex{Path: "/bin/false"}).Run(context.Background(), ".", "input").Status, ShouldEqual, NeedsUser)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			So((Codex{}).Run(ctx, "", "").Status, ShouldEqual, Canceled)
		})
		for _, tt := range []struct {
			name   string
			output string
			tail   string
			want   Status
		}{
			{"uses final agent message after progress and nonfatal item error",
				emit(`{"type":"item.completed","item":{"type":"agent_message","text":"working"}}`) +
					emit(`{"type":"item.completed","item":{"type":"error","message":"warning"}}`) + emit(okMessage) + emit(done), "", Completed},
			{"structured task needs user", emit(`{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"needs_user\",\"summary\":\"fixture input needed\",\"artifacts\":[]}"}}`) + emit(done), "", NeedsUser},
			{"tool item alone is not a task result", emit(`{"type":"item.completed","item":{"type":"command_execution","status":"completed","exit_code":0}}`) + emit(done), "", Failed},
			{"malformed final result", emit(`{"type":"item.completed","item":{"type":"agent_message","text":"plain reminder"}}`) + emit(done), "", Failed},
			{"message without terminal is unknown", emit(okMessage), "exit 1", Unknown},
			{"recovers after a stream interruption", emit(`{"type":"error","message":"stream disconnected before completion"}`) + emit(okMessage) + emit(done), "", Completed},
			{"successful output overrides an earlier auth diagnostic", emit(`{"type":"error","message":"unexpected status 401 Unauthorized: fixture"}`) + emit(okMessage) + emit(done), "", Completed},
			{"auth diagnostic without a valid result needs user", emit(`{"type":"error","message":"unexpected status 401 Unauthorized: fixture"}`) + emit(done), "", NeedsUser},
			{"stream interruption without a valid result is unknown", emit(`{"type":"error","message":"stream disconnected before completion"}`) + emit(done), "", Unknown},
			{"stream interruption without a terminal is unknown", emit(`{"type":"error","message":"stream disconnected before completion"}`) + emit(okMessage), "", Unknown},
			{"stream interruption does not override a failed turn", emit(`{"type":"error","message":"stream disconnected before completion"}`) + emit(okMessage) + emit(turnError), "exit 1", Failed},
			{"stream interruption with nonzero exit cannot establish success", emit(`{"type":"error","message":"stream disconnected before completion"}`) + emit(okMessage) + emit(done), "exit 1", Unknown},
			{"malformed stream cannot establish success", emit(`{"type":`) + emit(okMessage) + emit(done), "", Unknown},
			{"native turn failed", emit(okMessage) + emit(turnError), "exit 1", Failed},
			{"normal nonzero exit overrides successful turn", emit(okMessage) + emit(done), "exit 1", Failed},
			{"unexpected signal overrides complete output", emit(okMessage) + emit(done), "kill -TERM $$", Unknown},
			{"pinned HTTP error shape needs user", emit(`{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: missing credentials"}}`), "exit 1", NeedsUser},
			{"untrusted work directory needs user", "", `printf '%s\n' 'Not inside a trusted directory and --skip-git-repo-check was not specified.' >&2; exit 1`, NeedsUser},
			{"an auth-looking task message is not a native error", emit(`{"type":"item.completed","item":{"type":"agent_message","text":"unexpected status 401 Unauthorized: fixture prose"}}`) + emit(done), "", Failed},
			{"duplicate terminal", emit(okMessage) + emit(done) + emit(done), "", Unknown},
		} {
			Convey(tt.name, func() {
				bin := fixture(t, tt.output+tt.tail+"\n")
				got := (Codex{Path: bin}).Run(context.Background(), t.TempDir(), "fixture")
				So(got.Status, ShouldEqual, tt.want)
				if got.Reason != "" {
					So(got.Summary, ShouldBeEmpty)
				}
			})
		}
		Convey("uses stdin, scoped CODEX_HOME and a private temporary schema", func() {
			dir, home := t.TempDir(), t.TempDir()
			t.Setenv("CODEX_HOME", "not-the-configured-directory")
			bin := fixture(t, `
[ "$#" -eq 6 ]
[ "$1 $2 $3 $4 $6" = 'exec --json --skip-git-repo-check --output-schema -' ]
[ "$(stat -c %a "$5" 2>/dev/null || stat -f %Lp "$5")" = 600 ]
test -s "$5"
printf '%s' "$5" > schema-path
printf '%s' "$CODEX_HOME" > home
cat > prompt
`+emit(okMessage)+emit(done))
			prompt := "--fixture $HOME\n"
			got := (Codex{Path: bin, Home: home}).Run(context.Background(), dir, prompt)
			So(got.Status, ShouldEqual, Completed)
			So(got.Artifacts, ShouldResemble, []string{"report"})
			raw, err := os.ReadFile(filepath.Join(dir, "home"))
			So(err, ShouldBeNil)
			So(string(raw), ShouldEqual, home)
			raw, err = os.ReadFile(filepath.Join(dir, "prompt"))
			So(err, ShouldBeNil)
			So(string(raw), ShouldStartWith, prompt+"\n\n")
			So(string(raw), ShouldContainSubstring, "return only a JSON object")
			So(string(raw), ShouldContainSubstring, "non-empty summary")
			So(string(raw), ShouldEndWith, resultSchema)
			assertSchemaRemoved(t, dir)
		})
	})
}

func TestCodexUserError(t *testing.T) {
	Convey("Only pinned HTTP access errors need user intervention", t, func() {
		So(codexUserError("unexpected status 401 Unauthorized: denied"), ShouldBeTrue)
		So(codexUserError("unexpected status 403 Forbidden: denied"), ShouldBeTrue)
		So(codexUserError("prose unexpected status 401 Unauthorized: denied"), ShouldBeFalse)
		So(codexUserError("unexpected status 500 Internal Server Error:"), ShouldBeFalse)
	})
}

func TestCodexStderrNeedsUser(t *testing.T) {
	Convey("Trusted-directory and readonly initialization errors are actionable", t, func() {
		for _, line := range []string{
			"Error: Permission denied (os error 13)",
			"Not inside a trusted directory and --skip-git-repo-check was not specified.",
			"Error: failed to initialize in-process app-server client: attempt to write a readonly database",
			"Error: failed to initialize in-process app-server client: Permission denied (os error 13)",
		} {
			So(codexStderrNeedsUser(" \n"+line+"\n"), ShouldBeTrue)
		}
		So(codexStderrNeedsUser("attempt to write a readonly database"), ShouldBeFalse)
		So(codexStderrNeedsUser("Error: failed to initialize in-process app-server client: timeout"), ShouldBeFalse)
	})
}
