package agent

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestTRAEReal(t *testing.T) {
	path := os.Getenv("AGENT_WAKE_TRAE_BIN")
	if path == "" {
		t.Skip("set AGENT_WAKE_TRAE_BIN to opt in")
	}
	cfg := TRAE{
		Path: path,
		Home: t.TempDir(),
		Args: []string{"--sandbox", "read-only", "--ephemeral", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules"},
	}
	workdir := t.TempDir()
	for _, want := range []Status{Completed, Failed, NeedsUser} {
		t.Run(string(want), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			prompt := `This is a text-only smoke test. Do not call any tools, inspect files, or run commands. ` +
				`Return exactly this object: {"status":"` + string(want) + `","summary":"smoke","artifacts":[]}`
			got := cfg.Run(ctx, workdir, prompt)
			if got.Status != want || got.Reason != "" || got.Summary != "smoke" || got.Artifacts == nil || len(got.Artifacts) != 0 {
				t.Fatalf("expected structured %s; got status=%s reason=%q (task payload not logged)", want, got.Status, got.Reason)
			}
		})
	}
}
