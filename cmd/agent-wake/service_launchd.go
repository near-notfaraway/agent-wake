package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"agent-wake/internal/wake"
)

type launchctl func(...string) (string, error)

func systemLaunchctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/bin/launchctl", args...).CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return string(output), err
}

// launchService validates the command and manages the LaunchAgent for the data directory.
func launchService(action, dir string, args []string, control launchctl) (serviceStatus, error) {
	var status serviceStatus
	if runtime.GOOS != "darwin" {
		return status, invalid("LaunchAgent management requires macOS")
	}
	f := flags("service " + action)
	manifestDir := f.String("launch-agent-dir", "", "absolute existing directory for an isolated LaunchAgent plist")
	var runners wake.Runners
	var webhookPort int
	if action == "start" {
		runnerFlags(f, &runners)
		f.IntVar(&webhookPort, "webhook-port", 0, "IPv4 loopback webhook port; 0 disables")
	}
	if err := f.Parse(args); err != nil {
		return status, invalid(err.Error())
	}
	if f.NArg() != 0 || webhookPort < 0 || webhookPort > 65535 {
		return status, invalid("unexpected service argument or invalid --webhook-port")
	}
	if action == "start" {
		if err := runners.Validate(); err != nil {
			return status, err
		}
	}
	dir = filepath.Clean(dir)
	lock, err := wake.LockLaunch(dir, action == "start")
	if action != "start" && errors.Is(err, os.ErrNotExist) {
		status.Status = "stopped"
		return status, nil
	}
	if err != nil {
		return status, err
	}
	defer lock.Close()
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return status, err
	}
	if _, err := wake.SocketPath(dir); err != nil {
		return status, invalid(err.Error())
	}
	parent, err := agentDirectory(*manifestDir, action == "start")
	if err != nil {
		return status, err
	}
	digest := sha256.Sum256([]byte(dir))
	label := fmt.Sprintf("local.agent-wake.%x", digest[:16])
	domain := fmt.Sprintf("gui/%d", os.Geteuid())
	status.Target = domain + "/" + label
	path := filepath.Join(parent, label+".plist")
	state, err := inspectJob(control, status.Target, path)
	if err != nil {
		return status, err
	}
	status.Status = state
	if action == "status" {
		return status, nil
	}
	job := launchJob{status: status, label: label, domain: domain, dir: dir, path: path}
	if action == "stop" {
		return job.stop(control)
	}
	return job.start(runners, webhookPort, control)
}

// launchJob identifies the LaunchAgent and its on-disk plist.
type launchJob struct {
	status serviceStatus // Last verified state and target.
	label  string        // Label stored in the plist.
	domain string        // launchd domain that owns the job.
	dir    string        // Canonical service data directory.
	path   string        // Path to the plist.
}

func (j launchJob) stop(control launchctl) (serviceStatus, error) {
	status := j.status
	if status.Status != "stopped" {
		if err := launchCall(control, "bootout", status.Target); err != nil {
			return status, err
		}
		state, err := inspectJob(control, status.Target, j.path)
		if err != nil {
			return status, err
		}
		if state != "stopped" {
			return status, fmt.Errorf("LaunchAgent is still loaded after bootout")
		}
	}
	status.Status = "stopped"
	return status, removeManifest(j.path, j.label, j.dir)
}

// start registers the matching plist and cleans up only when registration state is verified.
func (j launchJob) start(runners wake.Runners, webhookPort int, control launchctl) (serviceStatus, error) {
	status := j.status
	program, err := foregroundProgram(j.dir, runners, webhookPort)
	if err != nil {
		return status, err
	}
	content, err := launchPlist(j.label, program)
	if err != nil {
		return status, err
	}
	existing, err := readManifest(j.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return status, err
	}
	if err == nil && !bytes.Equal(existing, content) {
		return status, &wake.Problem{Code: "conflict", Message: "LaunchAgent configuration differs; stop it before changing launch options"}
	}
	if status.Status != "stopped" {
		if existing == nil {
			return status, &wake.Problem{Code: "conflict", Message: "loaded LaunchAgent has no matching plist"}
		}
		return status, nil
	}
	if existing == nil {
		if err := publishManifest(j.path, content); err != nil {
			return status, err
		}
	}
	if err := launchCall(control, "bootstrap", j.domain, j.path); err != nil {
		// Bootstrap may have registered the job before reporting failure.
		state, probeErr := inspectJob(control, status.Target, j.path)
		if state != "stopped" && probeErr == nil {
			probeErr = launchCall(control, "bootout", status.Target)
			if probeErr == nil {
				state, probeErr = inspectJob(control, status.Target, j.path)
			}
		}
		if probeErr != nil || state != "stopped" {
			return status, errors.Join(err, probeErr, registrationUnverified(status.Target, j.path))
		}
		return status, errors.Join(err, removeManifest(j.path, j.label, j.dir))
	}
	status.Status, err = inspectJob(control, status.Target, j.path)
	if err != nil {
		// A failed inspection cannot authorize booting out a job whose origin was not verified.
		return status, errors.Join(err, registrationUnverified(status.Target, j.path))
	}
	if status.Status == "stopped" {
		err = errors.Join(fmt.Errorf("LaunchAgent %s did not remain loaded after bootstrap", status.Target), removeManifest(j.path, j.label, j.dir))
	}
	return status, err
}

func registrationUnverified(target, path string) error {
	return fmt.Errorf("registration or cleanup could not be verified for %s; plist retained at %s; inspect the job before retrying", target, path)
}

// agentDirectory resolves and validates the LaunchAgent directory.
func agentDirectory(override string, create bool) (string, error) {
	dir := override
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, "Library", "LaunchAgents")
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
	}
	if !filepath.IsAbs(dir) {
		return "", invalid("--launch-agent-dir must be absolute")
	}
	info, err := os.Lstat(filepath.Clean(dir))
	if override == "" && !create && errors.Is(err, os.ErrNotExist) {
		return dir, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", invalid("LaunchAgent directory must be owned by this user and not writable by other users")
	}
	return filepath.EvalSymlinks(dir)
}

// inspectJob reports the state only after checking the loaded job's plist path.
func inspectJob(control launchctl, target, path string) (string, error) {
	output, err := control("print", target)
	if err != nil {
		label := target[strings.LastIndexByte(target, '/')+1:]
		missing := fmt.Sprintf("Could not find service %q in domain ", label)
		for _, line := range strings.Split(output, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), missing) {
				return "stopped", nil
			}
		}
		return "", launchError("print", output, err)
	}
	var actual, state string
	for _, line := range strings.Split(output, "\n") {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
			switch key {
			case "path":
				if actual == "" {
					actual = value
				}
			case "state":
				if state == "" {
					state = value
				}
			}
		}
	}
	if actual != path {
		return "", &wake.Problem{Code: "conflict", Message: "loaded job does not match this LaunchAgent plist path"}
	}
	if state == "running" {
		return state, nil
	}
	return "loaded", nil
}

func launchCall(control launchctl, args ...string) error {
	output, err := control(args...)
	if err != nil {
		return launchError(args[0], output, err)
	}
	return nil
}

func launchError(action, output string, err error) error {
	return fmt.Errorf("launchctl %s failed: %w (%s)", action, err, strings.TrimSpace(output))
}

// launchPlist encodes the job label and argument vector as a LaunchAgent plist.
func launchPlist(label string, program []string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(xml.Header + `<plist version="1.0"><dict><key>Label</key>`)
	writeString := func(s string) error {
		if !utf8.ValidString(s) || strings.ContainsAny(s, "\r\n") ||
			strings.ContainsFunc(s, func(r rune) bool { return r < 32 && r != '\t' || r == '\uFFFE' || r == '\uFFFF' }) {
			return invalid("LaunchAgent arguments must be valid single-line XML strings")
		}
		b.WriteString("<string>")
		if err := xml.EscapeText(&b, []byte(s)); err != nil {
			return err
		}
		b.WriteString("</string>")
		return nil
	}
	if err := writeString(label); err != nil {
		return nil, err
	}
	b.WriteString("<key>ProgramArguments</key><array>")
	for _, arg := range program {
		if err := writeString(arg); err != nil {
			return nil, err
		}
	}
	b.WriteString("</array><key>RunAtLoad</key><true/><key>KeepAlive</key><true/></dict></plist>\n")
	return b.Bytes(), nil
}

// removeManifest removes only a plist that identifies the expected service.
func removeManifest(path, label, dir string) error {
	raw, err := readManifest(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc struct {
		Dict struct {
			Labels []string `xml:"string"`
			Args   []string `xml:"array>string"`
		} `xml:"dict"`
	}
	if xml.Unmarshal(raw, &doc) != nil || len(doc.Dict.Labels) != 1 || doc.Dict.Labels[0] != label ||
		len(doc.Dict.Args) < 5 || doc.Dict.Args[1] != "--data-dir" || doc.Dict.Args[2] != dir ||
		doc.Dict.Args[3] != "service" || doc.Dict.Args[4] != "foreground" {
		return fmt.Errorf("refusing to remove unrecognized plist %s", path)
	}
	return os.Remove(path)
}
