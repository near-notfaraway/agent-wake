package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

const doubaoResult = `{"type":"result","subtype":"success","is_error":false,"result":{"type":"text","content":"{\"status\":\"completed\",\"summary\":\"fixture\",\"artifacts\":[]}"}}`

func TestDoubaoRun(t *testing.T) {
	Convey("Doubao separates the CLI outcome from the task outcome", t, func() {
		for _, tc := range []struct {
			name, output, tail string
			want               Status
		}{
			{"successful task", doubaoResult, "", Completed},
			{"task reports failure", strings.Replace(doubaoResult, "completed", "failed", 1), "", Failed},
			{"task asks the user", strings.Replace(doubaoResult, "completed", "needs_user", 1), "", NeedsUser},
			{"invalid task result", strings.Replace(doubaoResult, "completed", "running", 1), "", Failed},
			{"non-text task result", strings.Replace(doubaoResult, `"type":"text"`, `"type":"image"`, 1), "", Failed},
			{"CLI reports failure", `{"type":"result","subtype":"error","is_error":true}`, "exit 1", Failed},
			{"missing error flag", strings.Replace(doubaoResult, `"is_error":false,`, "", 1), "", Unknown},
			{"nonzero exit contradicts success", doubaoResult, "exit 1", Unknown},
			{"missing terminal", "", "exit 1", Unknown},
			{"extra stdout", doubaoResult + "\n{}", "", Unknown},
		} {
			Convey(tc.name, func() {
				body := `set -eu
[ "$#" -eq 4 ]
[ "$*" = '--output-format json -p -' ]
cat > prompt
printf '%s\n' 'diagnostic' >&2
`
				if tc.output != "" {
					body += emit(tc.output)
				}
				dir := t.TempDir()
				got := (Doubao{Path: fixture(t, body+tc.tail+"\n")}).Run(context.Background(), dir, "task input")
				So(got.Status, ShouldEqual, tc.want)
				if got.Reason != "" {
					So(got.Summary, ShouldBeEmpty)
					So(got.Artifacts, ShouldBeNil)
				}
				raw, err := os.ReadFile(filepath.Join(dir, "prompt"))
				So(err, ShouldBeNil)
				So(string(raw), ShouldContainSubstring, "task input")
				So(string(raw), ShouldContainSubstring, "artifacts")
				So(string(raw), ShouldContainSubstring, "non-empty summary")
			})
		}
		Convey("rejects invalid and oversized prompts before starting", func() {
			runner := Doubao{Path: filepath.Join(t.TempDir(), "missing")}
			for _, prompt := range []string{"\xff", strings.Repeat("a", 262144), strings.Repeat("😀", 262144)} {
				So(runner.Run(context.Background(), t.TempDir(), prompt), ShouldResemble,
					outcome(NeedsUser, "doubao_prompt_invalid"))
			}
		})
		Convey("honors a canceled context before starting", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			So((Doubao{}).Run(ctx, "", ""), ShouldResemble, outcome(Canceled, "canceled"))
		})
	})
}
