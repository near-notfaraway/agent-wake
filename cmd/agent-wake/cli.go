package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"agent-wake/internal/wake"
)

const version = "1.0.0"

// versionOutput identifies the CLI build without contacting the service.
type versionOutput struct {
	Version string `json:"version"` // Release version of the executable.
}

func flags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

func invalid(message string) error {
	return &wake.Problem{Code: "invalid_argument", Message: message}
}

// run dispatches CLI commands to the service manager or the local API.
func run(args []string, stdin io.Reader) (any, error) {
	global := flags("agent-wake")
	dir := global.String("data-dir", "", "absolute path to private service data")
	showVersion := global.Bool("version", false, "print CLI version")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return usage(nil)
		}
		return nil, invalid(err.Error())
	}
	args = global.Args()
	if *showVersion {
		if len(args) != 0 {
			return nil, invalid("--version does not accept a command")
		}
		return versionOutput{Version: version}, nil
	}
	if len(args) == 0 {
		return usage(nil)
	}
	if args[0] == "help" {
		return usage(args[1:])
	}
	if len(args) > 1 && helpRequested(args[1:2]) {
		return usage(args[:1])
	}
	if len(args) > 2 && helpRequested(args[2:]) {
		return usage(args[:2])
	}
	socket, err := wake.SocketPath(*dir)
	if err != nil {
		return nil, invalid(err.Error())
	}
	if len(args) < 2 {
		return nil, invalid("expected a service, event, or execution command")
	}
	args, command := args[2:], args[0]+" "+args[1]
	method, path := http.MethodGet, ""
	q := url.Values{}
	var body []byte
	switch command {
	case "service start", "service stop", "service status":
		if runtime.GOOS == "linux" {
			return systemdService(command[len("service "):], *dir, args)
		}
		return launchService(command[len("service "):], *dir, args, systemLaunchctl)
	case "service foreground":
		f := flags(command)
		var runners wake.Runners
		runnerFlags(f, &runners)
		webhookPort := f.Int("webhook-port", 0, "IPv4 loopback webhook port; 0 disables")
		if err := f.Parse(args); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 0 || *webhookPort < 0 || *webhookPort > 65535 {
			return nil, invalid("unexpected foreground argument or invalid --webhook-port")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer cancel()
		var ready func() error
		if runtime.GOOS == "linux" {
			ready = systemdReady
		}
		return nil, wake.Serve(ctx, *dir, runners, *webhookPort, ready)
	case "event create", "event update":
		path = "/events"
		if command == "event update" {
			if len(args) == 0 || !validID(args[0]) {
				return nil, invalid("expected event update <id> --file <path|->")
			}
			q.Set("id", args[0])
			args = args[1:]
			path = "/event/update"
		}
		f := flags(command)
		file := f.String("file", "", "event JSON file, or - for stdin")
		if err := f.Parse(args); err != nil {
			return nil, invalid(err.Error())
		}
		if *file == "" || f.NArg() != 0 {
			return nil, invalid("expected --file <path|->")
		}
		if *file != "-" {
			in, err := os.Open(*file)
			if err != nil {
				return nil, invalid(err.Error())
			}
			defer in.Close()
			stdin = in
		}
		body, err = io.ReadAll(io.LimitReader(stdin, wake.MaxEventBytes+1))
		if err != nil || len(body) > wake.MaxEventBytes {
			return nil, invalid("event JSON is unreadable or exceeds 64 KiB")
		}
		method = http.MethodPost
	case "event list":
		if len(args) != 0 {
			return nil, invalid("expected event list")
		}
		path = "/events"
	case "execution list":
		f := flags(command)
		eventID := f.String("event-id", "", "filter by event ID")
		if err := f.Parse(args); err != nil {
			return nil, invalid(err.Error())
		}
		if f.NArg() != 0 {
			return nil, invalid("expected execution list [--event-id <id>]")
		}
		q.Set("event_id", *eventID)
		path = "/executions"
	case "event get", "execution get", "event pause", "event resume", "event cancel":
		if len(args) != 1 || !validID(args[0]) {
			return nil, invalid("expected " + command + " <id>")
		}
		q.Set("id", args[0])
		switch command {
		case "event get":
			path = "/event"
		case "execution get":
			path = "/execution"
		default:
			method, path = http.MethodPost, "/event/"+command[len("event "):]
		}
	case "execution stop", "execution continue":
		if len(args) == 0 || !validID(args[0]) || len(args) > 2 || (len(args) == 2 && args[1] != "--confirm-exited") {
			return nil, invalid("expected " + command + " <id> [--confirm-exited]")
		}
		q.Set("id", args[0])
		if len(args) == 2 {
			q.Set("confirm_exited", "true")
		}
		method, path = http.MethodPost, "/"+command[len("execution "):]
	default:
		return nil, invalid("unsupported command: " + command)
	}
	return call(*dir, socket, method, path, q, body)
}

func validID(id string) bool { return id != "" && id[0] != '-' }

func runnerFlags(f *flag.FlagSet, runners *wake.Runners) {
	f.StringVar(&runners.TRAE.Path, "trae-bin", "", "Absolute path to the TRAE executable")
	f.StringVar(&runners.TRAE.Home, "trae-home", "", "Override TRAE_HOME")
	f.Func("trae-arg", "Trusted option for TRAE exec; may be repeated", func(value string) error {
		runners.TRAE.Args = append(runners.TRAE.Args, value)
		return nil
	})
	f.StringVar(&runners.Codex.Path, "codex-bin", "", "Absolute path to the Codex executable")
	f.StringVar(&runners.Codex.Home, "codex-home", "", "Override CODEX_HOME")
	f.StringVar(&runners.Claude.Path, "claude-bin", "", "Absolute path to the Claude Code executable")
	f.StringVar(&runners.Claude.ConfigDir, "claude-config-dir", "", "Override CLAUDE_CONFIG_DIR")
	f.StringVar(&runners.Doubao.Path, "doubao-bin", "", "Absolute path to the Doubao executable")
}
