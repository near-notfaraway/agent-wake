package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"agent-wake/internal/wake"
)

// serviceStatus is the response returned by either service manager.
type serviceStatus struct {
	Target string `json:"target"` // Job identifier assigned by the service manager.
	Status string `json:"status"` // State reported for the managed job.
}

// foregroundProgram builds the argument vector used by both service managers.
func foregroundProgram(dir string, runners wake.Runners, webhookPort int) ([]string, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	program := []string{executable, "--data-dir", dir, "service", "foreground"}
	for _, option := range [][2]string{
		{"--trae-bin", runners.TRAE.Path}, {"--trae-home", runners.TRAE.Home},
	} {
		if option[1] != "" {
			program = append(program, option[:]...)
		}
	}
	for _, arg := range runners.TRAE.Args {
		program = append(program, "--trae-arg="+arg)
	}
	for _, option := range [][2]string{
		{"--codex-bin", runners.Codex.Path}, {"--codex-home", runners.Codex.Home},
		{"--claude-bin", runners.Claude.Path}, {"--claude-config-dir", runners.Claude.ConfigDir},
		{"--doubao-bin", runners.Doubao.Path},
	} {
		if option[1] != "" {
			program = append(program, option[:]...)
		}
	}
	if webhookPort != 0 {
		program = append(program, fmt.Sprintf("--webhook-port=%d", webhookPort))
	}
	return program, nil
}

func readManifest(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || info.Size() > 512<<10 {
		return nil, fmt.Errorf("%s is not a private agent-wake manifest", path)
	}
	return os.ReadFile(path)
}

func publishManifest(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agent-wake-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Link(tmp.Name(), path)
}
