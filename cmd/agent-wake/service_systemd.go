package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"agent-wake/internal/wake"
)

// systemdService validates the command and manages the systemd user unit for the data directory.
func systemdService(action, dir string, args []string) (serviceStatus, error) {
	var status serviceStatus
	f := flags("service " + action)
	var runners wake.Runners
	var port int
	if action == "start" {
		runnerFlags(f, &runners)
		f.IntVar(&port, "webhook-port", 0, "IPv4 loopback webhook port; 0 disables")
	}
	if err := f.Parse(args); err != nil {
		return status, invalid(err.Error())
	}
	if f.NArg() != 0 || port < 0 || port > 65535 {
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

	parent, err := systemdDirectory(action == "start")
	if err != nil {
		return status, err
	}
	digest := sha256.Sum256([]byte(dir))
	unit := fmt.Sprintf("agent-wake-%x.service", digest[:16])
	job := systemdJob{unit, filepath.Join(parent, unit), fmt.Sprintf("# agent-wake %s %q\n", unit, dir)}
	status.Target = unit
	existing, err := job.read()
	if err != nil {
		return status, err
	}
	status.Status, err = job.inspect(existing != nil)
	if err != nil {
		return status, err
	}
	if status.Status == "missing" {
		status.Status = "stopped"
	}
	switch action {
	case "status":
		return status, nil
	case "stop":
		if err := job.stop(existing != nil); err != nil {
			return status, err
		}
		status.Status = "stopped"
		return status, nil
	}
	status.Status, err = job.start(dir, runners, port, existing, status.Status)
	return status, err
}

// systemdDirectory resolves and checks the current user's unit directory.
func systemdDirectory(create bool) (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(config, "systemd", "user")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
	}
	info, err := os.Lstat(dir)
	if !create && errors.Is(err, os.ErrNotExist) {
		return dir, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", invalid("systemd user unit directory must be owned by this user and not writable by other users")
	}
	return dir, nil
}

// systemdJob identifies the user unit and the marker that verifies its ownership.
type systemdJob struct {
	unit   string // Unit name registered with systemd.
	path   string // Path to the unit file.
	marker string // Expected first line identifying the service.
}

func (j systemdJob) read() ([]byte, error) {
	raw, err := readManifest(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(raw, []byte(j.marker)) {
		return nil, &wake.Problem{Code: "conflict", Message: "unrecognized systemd user unit at " + j.path}
	}
	return raw, nil
}

// inspect reports unit state after checking which file systemd loaded.
func (j systemdJob) inspect(owned bool) (string, error) {
	output, err := systemctl("show", "-p", "LoadState", "-p", "FragmentPath", "-p", "ActiveState", j.unit)
	if err != nil {
		return "", err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	if props["LoadState"] == "not-found" && props["FragmentPath"] == "" {
		return "missing", nil
	}
	if !owned || props["FragmentPath"] != j.path {
		return "", &wake.Problem{Code: "conflict", Message: "systemd unit does not match " + j.path}
	}
	switch props["ActiveState"] {
	case "active":
		return "running", nil
	case "inactive", "failed":
		return "stopped", nil
	case "activating", "deactivating", "reloading":
		return "loaded", nil
	default:
		return "", fmt.Errorf("could not determine systemd state for %s", j.unit)
	}
}

// start publishes the expected unit, enables it, and checks that it reaches the running state.
func (j systemdJob) start(dir string, runners wake.Runners, port int, existing []byte, state string) (string, error) {
	program, err := foregroundProgram(dir, runners, port)
	if err != nil {
		return state, err
	}
	content, err := systemdUnit(j.marker, program)
	if err != nil {
		return state, err
	}
	if existing != nil && !bytes.Equal(existing, content) {
		return state, &wake.Problem{Code: "conflict", Message: "systemd configuration differs; stop it before changing launch options"}
	}
	if state != "stopped" {
		return state, nil
	}
	if existing == nil {
		if err := publishManifest(j.path, content); err != nil {
			return state, err
		}
	}
	// Enable the exact file only after the manager confirms which fragment it loaded.
	if _, err = systemctl("daemon-reload"); err == nil {
		var loaded string
		loaded, err = j.inspect(true)
		if err == nil && loaded == "missing" {
			err = fmt.Errorf("systemd user manager did not load unit %s; check its configuration directory", j.path)
		}
	}
	if err != nil {
		if existing == nil {
			err = errors.Join(err, j.remove())
		}
		return state, err
	}
	if _, err = systemctl("enable", "--now", j.unit); err != nil {
		return state, errors.Join(err, j.stop(true))
	}
	state, err = j.inspect(true)
	if err == nil && state != "running" {
		err = errors.Join(fmt.Errorf("systemd unit %s did not stay running", j.unit), j.stop(true))
	}
	return state, err
}

// stop disables a matching unit and removes its file once it is stopped.
func (j systemdJob) stop(owned bool) error {
	if !owned {
		return nil
	}
	state, err := j.inspect(true)
	if err != nil {
		return err
	}
	if state == "missing" {
		return j.remove()
	}
	if _, err := systemctl("disable", "--now", j.unit); err != nil {
		return err
	}
	state, err = j.inspect(true)
	if err != nil {
		return err
	}
	if state != "stopped" && state != "missing" {
		return fmt.Errorf("systemd unit %s did not stop; unit file retained at %s", j.unit, j.path)
	}
	return j.remove()
}

func (j systemdJob) remove() error {
	if err := os.Remove(j.path); err != nil {
		return err
	}
	_, err := systemctl("daemon-reload")
	return err
}

func systemctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user", "--no-ask-password"}, args...)...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("systemctl --user %s: %w (%s)", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func systemdUnit(marker string, program []string) ([]byte, error) {
	args := make([]string, 0, len(program))
	for _, arg := range program {
		if !utf8.ValidString(arg) || strings.ContainsAny(arg, "\x00\r\n") {
			return nil, invalid("systemd arguments must be valid single-line strings")
		}
		args = append(args, strconv.Quote(strings.ReplaceAll(arg, "%", "%%")))
	}
	// ':' disables systemd's environment variable expansion, including for literal dollar signs.
	return []byte(marker + "[Unit]\nDescription=agent-wake\n\n[Service]\nType=notify\nNotifyAccess=main\nExecStart=:" +
		strings.Join(args, " ") + "\nRestart=on-failure\nRestartSec=1s\nKillMode=mixed\nTimeoutStartSec=20s\nTimeoutStopSec=20s\n\n[Install]\nWantedBy=default.target\n"), nil
}

func systemdReady() error {
	socket := os.Getenv("NOTIFY_SOCKET")
	if socket == "" {
		return nil
	}
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err = conn.Write([]byte("READY=1"))
	return err
}
