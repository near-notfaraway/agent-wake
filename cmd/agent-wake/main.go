package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"agent-wake/internal/wake"
)

// main runs the CLI and writes its response in the requested format.
func main() {
	args := make([]string, 0, len(os.Args)-1)
	jsonOutput := false
	for _, arg := range os.Args[1:] {
		if arg == "--json" {
			jsonOutput = true
		} else {
			args = append(args, arg)
		}
	}
	out, err := run(args, os.Stdin)
	if !jsonOutput {
		switch result := out.(type) {
		case helpOutput:
			fmt.Fprint(os.Stdout, result.Usage)
			return
		case versionOutput:
			fmt.Fprintln(os.Stdout, result.Version)
			return
		}
	}
	var problem *wake.Problem
	if err != nil && !errors.As(err, &problem) {
		problem = &wake.Problem{Code: "internal", Message: err.Error()}
	}
	if out != nil || problem != nil || jsonOutput {
		w := os.Stdout
		if problem != nil && !jsonOutput {
			w = os.Stderr
		}
		if problem == nil && out == nil {
			out = struct{}{}
		}
		enc := json.NewEncoder(w)
		if !jsonOutput {
			enc.SetIndent("", "  ")
		}
		if err := enc.Encode(wake.Envelope{Data: out, Error: problem}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if problem != nil {
		os.Exit(1)
	}
}
