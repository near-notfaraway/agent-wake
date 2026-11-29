package wake

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"agent-wake/internal/agent"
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
		extra                    bool
	}{
		{"trae", r.TRAE.Path, "--trae-home", r.TRAE.Home, len(r.TRAE.Args) != 0},
		{"codex", r.Codex.Path, "--codex-home", r.Codex.Home, false},
		{"claude", r.Claude.Path, "--claude-config-dir", r.Claude.ConfigDir, false},
		{"doubao", r.Doubao.Path, "", "", false},
	} {
		binFlag := "--" + cfg.name + "-bin"
		if cfg.path == "" {
			if cfg.dir != "" || cfg.extra {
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

func (r Runners) run(ctx context.Context, name, dir, prompt string) agent.Outcome {
	switch name {
	case "trae":
		if r.TRAE.Path != "" {
			return r.TRAE.Run(ctx, dir, prompt)
		}
	case "codex":
		if r.Codex.Path != "" {
			return r.Codex.Run(ctx, dir, prompt)
		}
	case "claude":
		if r.Claude.Path != "" {
			return r.Claude.Run(ctx, dir, prompt)
		}
	case "doubao":
		if r.Doubao.Path != "" {
			return r.Doubao.Run(ctx, dir, prompt)
		}
	}
	return agent.Outcome{Status: agent.NeedsUser, Reason: "runner_not_configured"}
}
