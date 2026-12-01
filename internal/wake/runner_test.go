package wake

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agent-wake/internal/agent"
	"agent-wake/internal/wake/config"
	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestRunnersValidate(t *testing.T) {
	Convey("Every configured adapter requires an executable and absolute options", t, func() {
		So((Runners{TRAE: agent.TRAE{Path: "/bin/sh"}}).Validate(), ShouldBeNil)
		So((Runners{Codex: agent.Codex{Path: "/bin/sh"}, Claude: agent.Claude{Path: "/bin/sh"}}).Validate(), ShouldBeNil)
		file := filepath.Join(t.TempDir(), "not-executable")
		So(os.WriteFile(file, nil, 0600), ShouldBeNil)
		for _, r := range []Runners{
			{}, {TRAE: agent.TRAE{Home: "/tmp"}},
			{Codex: agent.Codex{Home: "/tmp"}}, {Claude: agent.Claude{ConfigDir: "/tmp"}},
			{TRAE: agent.TRAE{Path: "relative"}}, {Codex: agent.Codex{Path: file}},
			{Claude: agent.Claude{Path: t.TempDir()}}, {TRAE: agent.TRAE{Path: file + "/missing"}},
			{Codex: agent.Codex{Path: "/bin/sh", Home: "relative"}},
			{Claude: agent.Claude{Path: "/bin/sh", ConfigDir: "/tmp/\x00"}},
		} {
			err := r.Validate()
			So(err, ShouldNotBeNil)
			So(err.(*Problem).Code, ShouldEqual, "invalid_argument")
		}
	})
}

func TestRunnersRun(t *testing.T) {
	PatchConvey("Dispatch uses the saved adapter and forwards its arguments unchanged", t, func() {
		ctx := context.Background()
		r := Runners{TRAE: agent.TRAE{Path: "/trae"}, Codex: agent.Codex{Path: "/codex"}, Claude: agent.Claude{Path: "/claude"}}
		Mock(agent.TRAE.Run).To(func(cfg agent.TRAE, got context.Context, dir, prompt string) agent.Outcome {
			So(cfg.Path, ShouldEqual, "/trae")
			So(got, ShouldEqual, ctx)
			So(dir, ShouldEqual, "/work")
			So(prompt, ShouldEqual, "literal")
			return agent.Outcome{Status: agent.Completed, Summary: "trae"}
		}).Build()
		Mock(agent.Codex.Run).Return(agent.Outcome{Status: agent.Completed, Summary: "codex"}).Build()
		Mock(agent.Claude.Run).Return(agent.Outcome{Status: agent.Completed, Summary: "claude"}).Build()
		for _, name := range []string{"trae", "codex", "claude"} {
			cfg := config.Config{Agent: name, WorkDir: "/work"}
			So(r.run(ctx, cfg, "literal").Summary, ShouldEqual, name)
			So((Runners{}).run(ctx, cfg, "").Reason, ShouldEqual, "runner_not_configured")
		}
		So(r.run(ctx, config.Config{Agent: "other"}, "").Status, ShouldEqual, agent.NeedsUser)
	})
}
