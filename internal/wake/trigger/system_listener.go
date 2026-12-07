package trigger

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
)

const systemListenerName = "agent-wake-system-listener"

// CheckSystemListener checks the installed helper without locking subscription state.
func CheckSystemListener() error {
	_, err := systemListenerPath()
	return err
}

func SystemSupported() bool { return runtime.GOOS == "darwin" || runtime.GOOS == "linux" }

// SystemCapability describes support and the current subscription on this host.
type SystemCapability struct {
	Platform string   `json:"platform"`         // Platform of the service.
	Events   []string `json:"events"`           // Native notifications implemented on this platform.
	Status   string   `json:"status"`           // Listener availability and subscription state.
	Reason   string   `json:"reason,omitempty"` // Details about an unavailable or failed source.
}

func (w *SystemWatch) Capability() SystemCapability {
	result := SystemCapability{Platform: runtime.GOOS, Events: []string{}}
	if !SystemSupported() {
		result.Status, result.Reason = "unsupported", "system events are not implemented on "+runtime.GOOS
		return result
	}
	result.Events = []string{config.ApplicationLaunch, config.ApplicationTerminate, config.SessionUnlock, config.SystemWake, config.NetworkOnline}
	if _, err := systemListenerPath(); err != nil {
		result.Status, result.Reason = "unavailable", err.Error()
		return result
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	result.Status, result.Reason = w.status, w.reason
	if result.Status == "" || result.Status == "idle" {
		if len(w.rules) > 0 {
			result.Status = "starting"
		} else {
			result.Status = "idle"
		}
	}
	return result
}

func systemListenerPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", errors.New("could not resolve agent-wake executable")
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", errors.New("could not resolve agent-wake executable symlinks")
	}
	path := filepath.Join(filepath.Dir(exe), systemListenerName)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", fmt.Errorf("%s must be installed beside agent-wake", systemListenerName)
	}
	return path, nil
}

// Run maintains at most one listener and retries only after a reported source fault.
func (w *SystemWatch) Run(ctx context.Context, db *store.Store) error {
	if !SystemSupported() {
		return nil
	}
	retry := time.Second
	for ctx.Err() == nil {
		if _, rules, _ := w.request(0); len(rules) == 0 {
			w.setStatus("idle", "")
			retry = time.Second
			select {
			case <-ctx.Done():
			case <-w.changed:
			}
			continue
		}
		w.setStatus("starting", "")
		start := time.Now()
		sourceErr, storageErr := w.listen(ctx, db)
		if storageErr != nil {
			return storageErr
		}
		if ctx.Err() != nil || sourceErr == nil {
			continue
		}
		if err := w.listenerFailure(db, sourceErr.Error()); err != nil {
			return err
		}
		if time.Since(start) > 30*time.Second {
			retry = time.Second
		}
		timer := time.NewTimer(retry)
		select {
		case <-ctx.Done():
		case <-w.changed:
		case <-timer.C:
		}
		timer.Stop()
		retry = min(2*retry, 30*time.Second)
	}
	return nil
}

// systemRequest tells the helper which observations and snapshot to provide.
type systemRequest struct {
	Version     int              `json:"version"`               // Wire protocol version.
	Request     uint64           `json:"request"`               // Monotonic update identifier.
	Launch      bool             `json:"launch"`                // Forward application launches.
	Terminate   bool             `json:"terminate"`             // Forward application terminations.
	Unlock      bool             `json:"unlock"`                // Forward session unlocks.
	Wake        bool             `json:"wake"`                  // Forward system wake notifications.
	Network     bool             `json:"network"`               // Forward network unavailable-to-available transitions.
	Snapshot    bool             `json:"snapshot"`              // Report running applications before acknowledging.
	Executables map[string]uint8 `json:"executables,omitempty"` // Linux paths and lifecycle event mask.
}

// request combines enabled rules into one native subscription and its revision map.
func (w *SystemWatch) request(id uint64) (systemRequest, map[string]int64, map[string]int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	req := systemRequest{Version: 1, Request: id}
	rules, snapshots := make(map[string]int64), make(map[string]int64)
	for key, rule := range w.rules {
		t := rule.event.Config.Trigger
		if platform := t.Platform(); platform != "" && platform != runtime.GOOS {
			continue
		}
		if t.Executable != "" {
			if req.Executables == nil {
				req.Executables = make(map[string]uint8)
			}
			var mask uint8 = 1
			if t.Event == config.ApplicationTerminate {
				mask = 2
			}
			req.Executables[t.Executable] |= mask
		}
		req.Launch = req.Launch || t.Event == config.ApplicationLaunch
		req.Terminate = req.Terminate || t.Event == config.ApplicationTerminate
		req.Unlock = req.Unlock || t.Event == config.SessionUnlock
		req.Wake = req.Wake || t.Event == config.SystemWake
		req.Network = req.Network || t.Event == config.NetworkOnline
		rules[key] = rule.event.Revision
		if rule.snapshot {
			snapshots[key] = rule.event.Revision
		}
	}
	req.Snapshot = len(snapshots) != 0
	return req, rules, snapshots
}

// listen owns one child, cancels it on every return and waits for it to exit.
func (w *SystemWatch) listen(ctx context.Context, db *store.Store) (error, error) {
	path, err := systemListenerPath()
	if err != nil {
		return err, nil
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(child, path)
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("could not open system listener input"), nil
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("could not open system listener output"), nil
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start system listener: %w", err), nil
	}
	signals := make(chan systemSignal, 64)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer close(signals)
		readSystemSignals(child, out, signals)
	}()
	encoder := json.NewEncoder(in)
	send := func(req systemRequest) error {
		if pipe, ok := in.(*os.File); ok {
			if err := pipe.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
				return err
			}
		}
		return encoder.Encode(req)
	}
	sourceErr, storageErr := w.exchange(child, db, send, signals)
	in.Close()
	cancel()
	out.Close()
	<-readDone
	_ = cmd.Wait()
	return sourceErr, storageErr
}

// exchange activates committed rule revisions only after the helper acknowledges them.
func (w *SystemWatch) exchange(ctx context.Context, db *store.Store, send func(systemRequest) error, signals <-chan systemSignal) (error, error) {
	var active, pending, snapshots map[string]int64
	var request uint64
	var previous systemRequest
	var deadline <-chan time.Time
	dirty := true
	for {
		if pending == nil && dirty {
			request++
			req, rules, recovery := w.request(request)
			if len(rules) == 0 {
				return nil, nil
			}
			// Reopen Linux subscriptions when their native sources change.
			if runtime.GOOS == "linux" && previous.Request != 0 && ((previous.Unlock != req.Unlock) ||
				(previous.Wake != req.Wake) ||
				(previous.Network != req.Network) ||
				(len(previous.Executables) != 0 && len(req.Executables) == 0)) {
				return nil, nil
			}
			if err := send(req); err != nil {
				return errors.New("system listener subscription write failed"), nil
			}
			previous = req
			active = retainActive(active, rules)
			pending, snapshots, dirty = rules, recovery, false
			deadline = time.After(3 * time.Second)
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-deadline:
			return errors.New("system listener did not acknowledge the subscription"), nil
		case <-w.changed:
			dirty = true
		case msg, ok := <-signals:
			if !ok {
				return errors.New("system listener disconnected or sent invalid output; events may have been missed"), nil
			}
			switch msg.Kind {
			case "fault":
				return fmt.Errorf("system listener: %s; events may have been missed", msg.Reason), nil
			case "ready", "snapshot":
				if pending == nil || msg.Request != request {
					return errors.New("system listener returned an unexpected subscription response"), nil
				}
				if msg.Kind == "snapshot" {
					if err := w.register(db, msg, snapshots); err != nil {
						return nil, err
					}
					continue
				}
				active, pending, deadline = pending, nil, nil
				w.subscribed(maps.Clone(active))
			case "observation":
				if err := w.register(db, msg, active); err != nil {
					return nil, err
				}
			}
		}
	}
}

func retainActive(active, desired map[string]int64) map[string]int64 {
	for key, revision := range active {
		if desired[key] != revision {
			delete(active, key)
		}
	}
	return active
}

// readSystemSignals bounds and checks the child protocol before passing observations to registration.
func readSystemSignals(ctx context.Context, out io.Reader, signals chan<- systemSignal) {
	s := bufio.NewScanner(out)
	s.Buffer(make([]byte, 4096), 64<<10)
	for sequence := uint64(1); s.Scan(); sequence++ {
		var msg systemSignal
		if json.Unmarshal(s.Bytes(), &msg) != nil || msg.Version != 1 || msg.Sequence != sequence {
			return
		}
		switch msg.Kind {
		case "ready", "fault":
		case "observation", "snapshot":
			if !msg.validObservation() {
				return
			}
		default:
			return
		}
		select {
		case signals <- msg:
		case <-ctx.Done():
			return
		}
	}
}
