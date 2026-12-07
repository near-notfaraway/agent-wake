package trigger

import (
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
)

// SystemWatch holds committed rules and the status of their shared native listener.
type SystemWatch struct {
	mu      sync.Mutex            // Protects rule publication and capability queries.
	rules   map[string]systemRule // Enabled rules by ID.
	changed chan struct{}         // Coalesces notifications after committed changes.
	status  string                // Most recent listener state.
	reason  string                // Explanation of a listener failure.
	active  map[string]int64      // Rule revisions acknowledged by the current helper.
}

func NewSystemWatch() *SystemWatch {
	return &SystemWatch{rules: make(map[string]systemRule), changed: make(chan struct{}, 1)}
}

// Apply publishes a committed rule change without waiting for the listener.
func (w *SystemWatch) Apply(e store.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	old, found := w.rules[e.ID]
	if e.Config.Trigger.Type == "system" && e.Status == "enabled" {
		settings := e.Config.Trigger
		snapshot := old.snapshot || !found || old.event.Config.Trigger.SystemTrigger != settings.SystemTrigger ||
			old.event.Config.Trigger.Timezone != settings.Timezone
		w.rules[e.ID] = systemRule{event: e, snapshot: snapshot && settings.OnStart == "today"}
	} else if found {
		delete(w.rules, e.ID)
	} else {
		return
	}
	w.notify()
}

func (w *SystemWatch) notify() {
	select {
	case w.changed <- struct{}{}:
	default:
	}
}

func (w *SystemWatch) setStatus(state, reason string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status, w.reason = state, reason
	w.active = nil
}

func (w *SystemWatch) subscribed(rules map[string]int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, rev := range rules {
		if rule, ok := w.rules[id]; ok && rule.event.Revision == rev {
			rule.snapshot = false
			w.rules[id] = rule
		}
	}
	w.status, w.reason = "listening", ""
	w.active = rules
}

func (w *SystemWatch) RuleStatus(id string, revision int64) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status == "error" {
		return "error"
	}
	if w.status == "listening" && w.active[id] == revision {
		return "listening"
	}
	return "starting"
}

// register matches a native observation against the acknowledged rule versions.
func (w *SystemWatch) register(db *store.Store, msg systemSignal, rules map[string]int64) error {
	observed := signalTime(msg.ObservedAt)
	at, basis := observed, "observed_at"
	identity, instance := msg.BundleID, msg.Instance
	dataFields := map[string]any{
		"event": msg.Event, "pid": msg.PID, "observed_at": observed, "snapshot": msg.Kind == "snapshot",
	}
	if msg.Event == config.SessionUnlock || msg.Event == config.SystemWake || msg.Event == config.NetworkOnline {
		identity = msg.Session
		delete(dataFields, "pid")
		dataFields["instance"], dataFields["source"] = instance, "macos.nsworkspace"
		if msg.Event == config.SessionUnlock {
			dataFields["session"], dataFields["source"] = msg.Session, "macos.distributed_notification"
		}
		if runtime.GOOS == "linux" {
			dataFields["source"] = "linux.logind"
		}
		if msg.Event == config.NetworkOnline {
			dataFields["source"] = "macos.network"
			if runtime.GOOS == "linux" {
				dataFields["source"] = "linux.rtnetlink"
			}
		}
	} else if msg.Executable != "" {
		identity = msg.Executable
		dataFields["source"], dataFields["executable"], dataFields["instance"] = "linux.proc_connector", identity, instance
	} else {
		launched := signalTime(msg.LaunchedAt)
		instance = fmt.Sprint(launched.UnixMicro())
		dataFields["source"], dataFields["bundle_id"], dataFields["launched_at"] = "macos.nsworkspace", identity, launched
		if msg.Event == config.ApplicationLaunch {
			at, basis = launched, "launched_at"
		}
	}
	dataFields["time_basis"] = basis
	data, err := json.Marshal(dataFields)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, revision := range rules {
		rule, ok := w.rules[id]
		t := rule.event.Config.Trigger
		if !ok || revision != rule.event.Revision || msg.Event != t.Event || msg.BundleID != t.BundleID || msg.Executable != t.Executable {
			continue
		}
		loc := time.Local
		var err error
		if t.Timezone != "" {
			loc, err = time.LoadLocation(t.Timezone)
		}
		if err != nil {
			return err
		}
		day := at.In(loc).Format(time.DateOnly)
		if msg.Kind == "snapshot" && (t.OnStart != "today" || day != observed.In(loc).Format(time.DateOnly)) {
			continue
		}
		key := fmt.Sprintf("system/%s/%s/%d/%s", msg.Event, identity, msg.PID, instance)
		if t.Dedupe == "day" {
			dayIdentity := identity
			if msg.Event == config.SessionUnlock {
				dayIdentity = ""
			}
			key = fmt.Sprintf("system/%s/%s/%s", msg.Event, dayIdentity, day)
		}
		accepted, err := db.RegisterObserved(rule.event, key, at, data)
		if err != nil {
			return err
		}
		if accepted && rule.event.Config.Mode == "once" {
			delete(w.rules, id)
			w.notify()
		}
	}
	return nil
}

// listenerFailure records the observation gap against each current rule.
func (w *SystemWatch) listenerFailure(db *store.Store, reason string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.status, w.reason = "error", reason
	w.active = nil
	for id, rule := range w.rules {
		if err := db.RecordTriggerError(rule.event, time.Now(), reason); err != nil {
			return err
		}
		rule.snapshot = rule.event.Config.Trigger.OnStart == "today"
		w.rules[id] = rule
	}
	return nil
}

// systemRule tracks whether the current activation needs a launch snapshot.
type systemRule struct {
	event    store.Event // Committed configuration and revision.
	snapshot bool        // Whether to check running applications for this activation.
}

// systemSignal is one versioned message emitted by a native listener.
type systemSignal struct {
	Version    int     `json:"version"`     // Wire protocol version.
	Sequence   uint64  `json:"sequence"`    // Strict message order within this process.
	Kind       string  `json:"kind"`        // Observation, snapshot item, acknowledgement or fault.
	Request    uint64  `json:"request"`     // Subscription update associated with the response.
	Event      string  `json:"event"`       // Normalized native event.
	Session    string  `json:"session"`     // Session identity for an unlock observation.
	BundleID   string  `json:"bundle_id"`   // Native Bundle ID.
	Executable string  `json:"executable"`  // Executable path read from Linux procfs.
	Instance   string  `json:"instance"`    // Process exec identity or unique native occurrence.
	PID        int     `json:"pid"`         // Native process identifier.
	LaunchedAt float64 `json:"launched_at"` // Native process launch time in Unix seconds.
	ObservedAt float64 `json:"observed_at"` // Native callback or snapshot receipt time in Unix seconds.
	Reason     string  `json:"reason"`      // Fixed diagnostic reported for a source fault.
}

func (s systemSignal) validObservation() bool {
	if s.Event == config.SessionUnlock || s.Event == config.SystemWake || s.Event == config.NetworkOnline {
		sessionValid := s.Session != "" && len(s.Session) <= 255
		if s.Event != config.SessionUnlock {
			sessionValid = s.Session == ""
		}
		return s.Kind == "observation" && s.ObservedAt > 0 && sessionValid &&
			s.Instance != "" && len(s.Instance) <= 80 && s.PID == 0 && s.BundleID == "" && s.Executable == "" && s.LaunchedAt == 0
	}
	if s.PID <= 0 || s.ObservedAt <= 0 || (s.Event != config.ApplicationLaunch && s.Event != config.ApplicationTerminate) {
		return false
	}
	if s.Executable != "" {
		return s.Kind == "observation" && s.BundleID == "" && s.Instance != "" && len(s.Instance) <= 80
	}
	return s.BundleID != "" && len(s.BundleID) <= 255 && s.LaunchedAt > 0 && s.ObservedAt >= s.LaunchedAt &&
		(s.Kind != "snapshot" || s.Event == config.ApplicationLaunch)
}

func signalTime(seconds float64) time.Time {
	// Normalize both paths to microseconds so the same native launch has the same key.
	return time.UnixMicro(int64(math.Round(seconds * 1e6))).UTC()
}
