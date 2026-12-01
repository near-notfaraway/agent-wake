package wake

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"agent-wake/internal/agent"
	"agent-wake/internal/wake/config"
)

// Runners selects among the configured Agent CLI adapters.
type Runners struct {
	TRAE   agent.TRAE   // TRAE CLI options.
	Codex  agent.Codex  // Codex CLI options.
	Claude agent.Claude // Claude Code CLI options.
	Doubao agent.Doubao // Doubao CLI options.
}

// Validate checks that at least one adapter has a usable executable and options.
func (r Runners) Validate() error {
	count := 0
	for _, cfg := range []struct {
		name, path, dirFlag, dir string
	}{
		{"trae", r.TRAE.Path, "--trae-home", r.TRAE.Home},
		{"codex", r.Codex.Path, "--codex-home", r.Codex.Home},
		{"claude", r.Claude.Path, "--claude-config-dir", r.Claude.ConfigDir},
		{name: "doubao", path: r.Doubao.Path, dirFlag: "", dir: ""},
	} {
		binFlag := "--" + cfg.name + "-bin"
		if cfg.path == "" {
			if cfg.dir != "" {
				return &Problem{"invalid_argument", binFlag + " is required when setting its options"}
			}
			continue
		}
		if !filepath.IsAbs(cfg.path) || (cfg.dir != "" && (!filepath.IsAbs(cfg.dir) || strings.ContainsRune(cfg.dir, 0))) {
			if cfg.dirFlag == "" {
				return &Problem{"invalid_argument", binFlag + " must be an absolute path"}
			}
			return &Problem{"invalid_argument", binFlag + " and any " + cfg.dirFlag + " must be absolute paths"}
		}
		if info, err := os.Stat(cfg.path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return &Problem{"invalid_argument", binFlag + " must name an executable regular file"}
		}
		count++
	}
	if count == 0 {
		return &Problem{"invalid_argument", "set at least one of --trae-bin, --codex-bin, --claude-bin or --doubao-bin"}
	}
	return nil
}

// run dispatches a saved execution to the configured adapter.
func (r Runners) run(ctx context.Context, cfg config.Config, prompt string) agent.Outcome {
	switch cfg.Agent {
	case "trae":
		if r.TRAE.Path != "" {
			r.TRAE.Args = cfg.AgentArgs
			return r.TRAE.Run(ctx, cfg.WorkDir, prompt)
		}
	case "codex":
		if r.Codex.Path != "" {
			r.Codex.Args = cfg.AgentArgs
			return r.Codex.Run(ctx, cfg.WorkDir, prompt)
		}
	case "claude":
		if r.Claude.Path != "" {
			r.Claude.Args = cfg.AgentArgs
			return r.Claude.Run(ctx, cfg.WorkDir, prompt)
		}
	case "doubao":
		if r.Doubao.Path != "" {
			r.Doubao.Args = cfg.AgentArgs
			return r.Doubao.Run(ctx, cfg.WorkDir, prompt)
		}
	}
	return agent.Outcome{Status: agent.NeedsUser, Reason: "runner_not_configured"}
}
