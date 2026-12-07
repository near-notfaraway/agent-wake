package main

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	loginService = "org.freedesktop.login1"
	loginManager = loginService + ".Manager"
	loginSession = loginService + ".Session"
	loginPath    = dbus.ObjectPath("/org/freedesktop/login1")
)

// logindWatch subscribes to system sleep cycles and this user's graphical session lock hints.
type logindWatch struct {
	conn     *dbus.Conn               // Private system bus connection.
	signals  chan *dbus.Signal        // Ordered native property and session notifications.
	locked   map[dbus.ObjectPath]bool // Last known lock state of each eligible session.
	sleeping bool                     // Whether this subscription observed a sleep preparation.
}

// newLogindWatch subscribes before taking any requested graphical session baseline.
func newLogindWatch(ctx context.Context, unlock bool) (*logindWatch, error) {
	conn, err := dbus.ConnectSystemBus(dbus.WithSignalHandler(dbus.NewSequentialSignalHandler()))
	if err != nil {
		return nil, err
	}
	w := &logindWatch{conn: conn, signals: make(chan *dbus.Signal, 128), locked: make(map[dbus.ObjectPath]bool)}
	conn.Signal(w.signals)
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	managerMatch := []dbus.MatchOption{dbus.WithMatchSender(loginService),
		dbus.WithMatchInterface(loginManager), dbus.WithMatchObjectPath(loginPath)}
	if !unlock {
		managerMatch = append(managerMatch, dbus.WithMatchMember("PrepareForSleep"))
	}
	matches := [][]dbus.MatchOption{
		managerMatch,
		{dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"),
			dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, loginService)},
	}
	if unlock {
		matches = append(matches, []dbus.MatchOption{dbus.WithMatchSender(loginService),
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"), dbus.WithMatchMember("PropertiesChanged"),
			dbus.WithMatchPathNamespace(loginPath), dbus.WithMatchArg(0, loginSession)})
	}
	for _, match := range matches {
		if err := conn.AddMatchSignalContext(ctx, match...); err != nil {
			return nil, err
		}
	}
	if !unlock {
		if err := conn.Object(loginService, loginPath).CallWithContext(ctx,
			"org.freedesktop.DBus.Properties.Get", 0, loginManager, "PreparingForSleep").Err; err != nil {
			return nil, err
		}
		ok = true
		return w, nil
	}
	var sessions []loginSessionInfo
	if err := conn.Object(loginService, loginPath).CallWithContext(ctx, loginManager+".ListSessions", 0).Store(&sessions); err != nil {
		return nil, err
	}
	for _, session := range sessions {
		if session.UID == uint32(os.Getuid()) {
			if err := w.baseline(ctx, session.Path); err != nil {
				return nil, err
			}
		}
	}
	ok = true
	return w, nil
}

// baseline excludes other users, remote sessions and terminals from unlock observations.
func (w *logindWatch) baseline(ctx context.Context, path dbus.ObjectPath) error {
	var props map[string]dbus.Variant
	err := w.conn.Object(loginService, path).CallWithContext(ctx,
		"org.freedesktop.DBus.Properties.GetAll", 0, loginSession).Store(&props)
	if err != nil {
		// A session can disappear between ListSessions/SessionNew and GetAll.
		var busErr dbus.Error
		if errors.As(err, &busErr) && (busErr.Name == loginService+".NoSuchSession" ||
			busErr.Name == "org.freedesktop.DBus.Error.UnknownObject") {
			return nil
		}
		return err
	}
	user, ok := props["User"].Value().([]any)
	if !ok || len(user) != 2 || user[0] != uint32(os.Getuid()) {
		return nil
	}
	kind := props["Type"].Value()
	if (kind != "x11" && kind != "wayland") || props["Remote"].Value() != false {
		return nil
	}
	locked, ok := props["LockedHint"].Value().(bool)
	if !ok {
		return errors.New("logind session omitted LockedHint")
	}
	w.locked[path] = locked
	return nil
}

// observe emits completed sleep cycles and known lock-to-unlock transitions.
func (w *logindWatch) observe(ctx context.Context, sig *dbus.Signal) (map[string]any, error) {
	if sig == nil {
		return nil, errors.New("logind signal stream closed")
	}
	switch sig.Name {
	case loginManager + ".PrepareForSleep":
		var sleeping bool
		if err := dbus.Store(sig.Body, &sleeping); err != nil {
			return nil, err
		}
		woke := w.sleeping && !sleeping
		w.sleeping = sleeping
		if woke {
			return map[string]any{
				"event": "system.wake", "instance": rand.Text(),
				"observed_at": float64(time.Now().UnixMicro()) / 1e6,
			}, nil
		}
	case "org.freedesktop.DBus.NameOwnerChanged":
		return nil, errors.New("logind restarted; native events may have been missed")
	case loginManager + ".SessionNew", loginManager + ".SessionRemoved":
		var id string
		var path dbus.ObjectPath
		if err := dbus.Store(sig.Body, &id, &path); err != nil {
			return nil, err
		}
		if sig.Name == loginManager+".SessionRemoved" {
			delete(w.locked, path)
			return nil, nil
		}
		return nil, w.baseline(ctx, path)
	case "org.freedesktop.DBus.Properties.PropertiesChanged":
		previous, known := w.locked[sig.Path]
		if !known {
			return nil, nil
		}
		var iface string
		var changed map[string]dbus.Variant
		var invalidated []string
		if err := dbus.Store(sig.Body, &iface, &changed, &invalidated); err != nil {
			return nil, err
		}
		if iface != loginSession {
			return nil, nil
		}
		value, found := changed["LockedHint"]
		if !found {
			for _, name := range invalidated {
				if name == "LockedHint" {
					err := w.conn.Object(loginService, sig.Path).CallWithContext(ctx,
						"org.freedesktop.DBus.Properties.Get", 0, loginSession, "LockedHint").Store(&value)
					if err != nil {
						return nil, err
					}
					found = true
				}
			}
		}
		if !found {
			return nil, nil
		}
		locked, ok := value.Value().(bool)
		if !ok {
			return nil, errors.New("invalid logind LockedHint")
		}
		w.locked[sig.Path] = locked
		if previous && !locked {
			return map[string]any{
				"event": "session.unlock", "session": string(sig.Path), "instance": rand.Text(),
				"observed_at": float64(time.Now().UnixMicro()) / 1e6,
			}, nil
		}
	}
	return nil, nil
}

// loginSessionInfo matches the ListSessions D-Bus tuple.
type loginSessionInfo struct {
	ID   string          // Native session identifier.
	UID  uint32          // Owner's Unix user identifier.
	User string          // Owner's user name.
	Seat string          // Local seat identifier.
	Path dbus.ObjectPath // Session object providing LockedHint.
}
