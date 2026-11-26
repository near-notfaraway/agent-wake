package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"agent-wake/internal/wake"
)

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
	if help, ok := out.(helpOutput); ok && !jsonOutput {
		fmt.Fprint(os.Stdout, help.Usage)
		return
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

func flags(name string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return f
}

func invalid(message string) error {
	return &wake.Problem{Code: "invalid_argument", Message: message}
}

type helpOutput struct {
	Usage string `json:"usage"`
}

const usagePrefix = "Usage: agent-wake --data-dir <absolute-path> "

func usage(target []string) (any, error) {
	command := strings.Join(target, " ")
	var text string
	switch command {
	case "":
		text = usagePrefix + `<command> [arguments] [--json]

Schedule and trigger local agent tasks on macOS.

Commands:
  service     Start, stop, or inspect the service
  event       Register and manage events
  execution   Inspect, continue, or stop executions

For help, run agent-wake help [command [subcommand]] or add -h or --help.
Global options:
  --data-dir <absolute-path>  Private service data directory
  --json                      Write JSON output
`
	case "service":
		text = usagePrefix + "service <start|stop|status|foreground>\n"
	case "event":
		text = usagePrefix + "event <create|update|get|list|pause|resume|cancel>\n"
	case "execution":
		text = usagePrefix + "execution <get|list|continue|stop>\n"
	case "service start", "service stop", "service status", "service foreground":
		f := flags(command)
		if command != "service foreground" {
			f.String("launch-agent-dir", "", "Absolute path to a LaunchAgent directory for isolated testing")
		}
		if command == "service start" || command == "service foreground" {
			runnerFlags(f, &wake.Runners{})
			f.Int("webhook-port", 0, "IPv4 loopback webhook port; 0 disables it")
		}
		text = usagePrefix + command + " [options]\n\nOptions:\n"
		f.VisitAll(func(option *flag.Flag) {
			value, description := flag.UnquoteUsage(option)
			text += fmt.Sprintf("  --%s <%s>  %s\n", option.Name, value, description)
		})
	case "event create", "event update":
		text = usagePrefix + command
		if command == "event update" {
			text += " <event-id>"
		}
		text += " --file <path|->\n\nUse --file - to read JSON from standard input.\n"
	case "event get", "event pause", "event resume", "event cancel":
		text = usagePrefix + command + " <event-id>\n"
	case "event list":
		text = usagePrefix + command + "\n"
	case "execution list":
		text = usagePrefix + command + " [--event-id <event-id>]\n"
	case "execution get":
		text = usagePrefix + command + " <execution-id>\n"
	case "execution continue", "execution stop":
		text = usagePrefix + command + " <execution-id> [--confirm-exited]\n\nUse --confirm-exited only after confirming the previous process has exited.\n"
	default:
		return nil, invalid("unsupported help topic: " + command)
	}
	return helpOutput{Usage: text}, nil
}

// Value options can take a literal "-h" or "--help", so only inspect flag positions.
func helpRequested(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			return true
		case "--":
			return false
		case "--confirm-exited":
		default:
			if strings.HasPrefix(args[i], "-") && !strings.Contains(args[i], "=") {
				i++
			}
		}
	}
	return false
}

func run(args []string, stdin io.Reader) (any, error) {
	global := flags("agent-wake")
	dir := global.String("data-dir", "", "absolute path to private service data")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return usage(nil)
		}
		return nil, invalid(err.Error())
	}
	args = global.Args()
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
		return nil, wake.Serve(ctx, *dir, runners, *webhookPort)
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
}

func call(dir, socket, method, path string, query url.Values, body []byte) (any, error) {
	unavailable := &wake.Problem{Code: "service_unavailable", Message: "could not reach the private foreground service"}
	if err := wake.CheckSocket(dir, socket); err != nil {
		return nil, unavailable
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	u := url.URL{Scheme: "http", Host: "unix", Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequest(method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer resp.Body.Close()
	var out struct {
		Data  json.RawMessage `json:"data"`
		Error *wake.Problem   `json:"error"`
	}
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(&out); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return nil, unavailable
	}
	if out.Error != nil {
		return nil, out.Error
	}
	if resp.StatusCode != http.StatusOK || len(out.Data) == 0 {
		return nil, unavailable
	}
	return out.Data, nil
}
