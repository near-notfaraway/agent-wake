package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	ApplicationLaunch    = "application.launch"
	ApplicationTerminate = "application.terminate"
	SessionUnlock        = "session.unlock"
	SystemWake           = "system.wake"
	NetworkOnline        = "network.online"
)

// SystemTrigger selects a native event and its delivery policy.
type SystemTrigger struct {
	Event      string `json:"event,omitempty"`      // Supported application, session, power or network notification.
	BundleID   string `json:"bundle_id,omitempty"`  // macOS application identifier.
	Executable string `json:"executable,omitempty"` // Linux executable identity.
	Dedupe     string `json:"dedupe,omitempty"`     // Occurrence or calendar day.
	OnStart    string `json:"on_start,omitempty"`   // Whether to recover launches from today.
}

// Platform returns the identity's platform, or empty for an event without application identity.
func (t SystemTrigger) Platform() string {
	if t.Event == SessionUnlock || t.Event == SystemWake || t.Event == NetworkOnline {
		return ""
	}
	if t.BundleID != "" {
		return "darwin"
	}
	return "linux"
}

var bundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9.-]+$`)

// validate enforces the supported event, identity and recovery policy combinations.
func (t *SystemTrigger) validate(zone string) error {
	switch t.Event {
	case ApplicationLaunch, ApplicationTerminate:
		if (t.BundleID == "") == (t.Executable == "") {
			return fmt.Errorf("expected exactly one of bundle_id or executable")
		}
	case SessionUnlock, SystemWake, NetworkOnline:
		if t.BundleID != "" || t.Executable != "" {
			return fmt.Errorf("%s does not accept bundle_id or executable", t.Event)
		}
	default:
		return fmt.Errorf("expected application.launch, application.terminate, session.unlock, system.wake or network.online")
	}
	if t.BundleID != "" && (len(t.BundleID) > 255 || !bundleIDPattern.MatchString(t.BundleID)) {
		return fmt.Errorf("invalid bundle_id")
	}
	if t.Executable != "" && (!filepath.IsAbs(t.Executable) || filepath.Clean(t.Executable) != t.Executable || len(t.Executable) >= 4096 || strings.ContainsRune(t.Executable, 0)) {
		return fmt.Errorf("executable must be a clean absolute path")
	}
	if t.Dedupe == "" {
		t.Dedupe = "occurrence"
	}
	if t.Dedupe != "occurrence" && t.Dedupe != "day" {
		return fmt.Errorf("expected dedupe occurrence or day")
	}
	if t.OnStart == "" {
		t.OnStart = "ignore"
	}
	if t.OnStart != "ignore" && !(t.OnStart == "today" && t.Event == ApplicationLaunch && t.BundleID != "") {
		return fmt.Errorf("on_start today requires a macOS application.launch event")
	}
	if _, err := time.LoadLocation(zone); err != nil {
		return fmt.Errorf("timezone must be an IANA time zone")
	}
	return nil
}
