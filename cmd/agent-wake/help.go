package main

import (
	"flag"
	"fmt"
	"runtime"
	"strings"

	"agent-wake/internal/wake"
)

// helpOutput holds the text for the requested CLI help topic.
type helpOutput struct {
	Usage string `json:"usage"` // Rendered command help.
}

const usagePrefix = "Usage: agent-wake --data-dir <absolute-path> "

// usage returns the help text for a command or command group.
func usage(target []string) (any, error) {
	command := strings.Join(target, " ")
	var text string
	switch command {
	case "":
		text = usagePrefix + `<command> [arguments] [--json]

Schedule and trigger local agent tasks on macOS and Linux.

Commands:
  service     Start, stop, or inspect the service
  event       Register and manage events
  execution   Inspect, continue, or stop executions
  system      Inspect native trigger support

For help, run agent-wake help [command [subcommand]] or add -h or --help.
Global options:
  --data-dir <absolute-path>  Private service data directory
  --version                   Print CLI version
  --json                      Write JSON output
`
	case "service":
		text = usagePrefix + "service <start|stop|status|foreground>\n"
		text += "\nBackground service: LaunchAgent on macOS, systemd user service on Linux.\n"
	case "event":
		text = usagePrefix + "event <create|update|get|list|pause|resume|cancel>\n"
	case "execution":
		text = usagePrefix + "execution <get|list|continue|stop>\n"
	case "system", "system capabilities":
		text = usagePrefix + "system capabilities\n"
	case "service start", "service stop", "service status", "service foreground":
		f := flags(command)
		if runtime.GOOS == "darwin" && command != "service foreground" {
			f.String("launch-agent-dir", "", "Absolute path to a LaunchAgent directory for isolated testing")
		}
		if command == "service start" || command == "service foreground" {
			runnerFlags(f, &wake.Runners{})
			f.Int("webhook-port", 0, "IPv4 loopback webhook port; 0 disables it")
		}
		text = usagePrefix + command + "\n"
		if runtime.GOOS == "darwin" || command == "service start" || command == "service foreground" {
			text = usagePrefix + command + " [options]\n\nOptions:\n"
		}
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
