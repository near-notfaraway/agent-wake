package main

import (
	"context"
	"errors"
	"os"
	"testing"

	. "github.com/bytedance/mockey"
	"github.com/godbus/dbus/v5"
	. "github.com/smartystreets/goconvey/convey"
)

func TestNewLogindWatch(t *testing.T) {
	PatchConvey("A wake-only listener never queries graphical sessions", t, func() {
		conn := &dbus.Conn{}
		Mock(dbus.ConnectSystemBus).Return(conn, nil).Build()
		Mock((*dbus.Conn).Signal).Return().Build()
		Mock((*dbus.Conn).AddMatchSignalContext).Return(nil).Build()
		Mock((*dbus.Conn).Close).Return(nil).Build()
		Mock((*dbus.Object).CallWithContext).To(func(_ *dbus.Object, _ context.Context, method string, _ dbus.Flags, args ...any) *dbus.Call {
			if method == "org.freedesktop.DBus.Properties.Get" && len(args) == 2 &&
				args[0] == loginManager && args[1] == "PreparingForSleep" {
				return &dbus.Call{Body: []any{dbus.MakeVariant(false)}}
			}
			return &dbus.Call{Err: errors.New("graphical queries unavailable")}
		}).Build()
		w, err := newLogindWatch(context.Background(), false)
		So(err, ShouldBeNil)
		So(w.conn, ShouldEqual, conn)
		So(w.locked, ShouldBeEmpty)
		PatchConvey("Unlock subscriptions still require the session baseline", func() {
			_, err := newLogindWatch(context.Background(), true)
			So(err, ShouldNotBeNil)
		})
		PatchConvey("An unavailable logind is reported before acknowledging the subscription", func() {
			Mock((*dbus.Object).CallWithContext).Return(&dbus.Call{Err: errors.New("logind unavailable")}).Build()
			_, err := newLogindWatch(context.Background(), false)
			So(err, ShouldNotBeNil)
		})
	})
}

func TestLogindWatchBaseline(t *testing.T) {
	PatchConvey("The baseline tracks only this user's local X11 and Wayland sessions", t, func() {
		path := dbus.ObjectPath("/org/freedesktop/login1/session/_32")
		for _, kind := range []string{"x11", "wayland", "tty"} {
			for _, remote := range []bool{false, true} {
				for _, uid := range []uint32{uint32(os.Getuid()), uint32(os.Getuid()) + 1} {
					props := map[string]dbus.Variant{
						"User": dbus.MakeVariant([]any{uid, dbus.ObjectPath("/org/freedesktop/login1/user/_501")}),
						"Type": dbus.MakeVariant(kind), "Remote": dbus.MakeVariant(remote),
						"LockedHint": dbus.MakeVariant(true),
					}
					mock := Mock((*dbus.Object).CallWithContext).Return(&dbus.Call{Body: []any{props}}).Build()
					w := logindWatch{conn: &dbus.Conn{}, locked: make(map[dbus.ObjectPath]bool)}
					So(w.baseline(context.Background(), path), ShouldBeNil)
					_, tracked := w.locked[path]
					So(tracked, ShouldEqual, kind != "tty" && !remote && uid == uint32(os.Getuid()))
					mock.UnPatch()
				}
			}
		}
	})
}

func TestLogindWatchObserve(t *testing.T) {
	Convey("Each logind sleep cycle emits one wake without requiring a graphical session", t, func() {
		w := logindWatch{}
		sleep := func(value bool) *dbus.Signal {
			return &dbus.Signal{Path: loginPath, Name: loginManager + ".PrepareForSleep", Body: []any{value}}
		}
		msg, err := w.observe(context.Background(), sleep(false))
		So(err, ShouldBeNil)
		So(msg, ShouldBeNil)
		msg, err = w.observe(context.Background(), sleep(true))
		So(err, ShouldBeNil)
		So(msg, ShouldBeNil)
		msg, err = w.observe(context.Background(), sleep(false))
		So(err, ShouldBeNil)
		So(msg, ShouldNotBeNil)
		So(msg["event"], ShouldEqual, "system.wake")
		So(msg["session"], ShouldBeNil)
		So(msg["instance"], ShouldNotBeEmpty)
		duplicate, err := w.observe(context.Background(), sleep(false))
		So(err, ShouldBeNil)
		So(duplicate, ShouldBeNil)
		_, err = w.observe(context.Background(), sleep(true))
		So(err, ShouldBeNil)
		next, err := w.observe(context.Background(), sleep(false))
		So(err, ShouldBeNil)
		So(next["instance"], ShouldNotEqual, msg["instance"])
		_, err = w.observe(context.Background(), &dbus.Signal{Name: loginManager + ".PrepareForSleep", Body: []any{"false"}})
		So(err, ShouldNotBeNil)
	})
	Convey("Only a tracked locked-to-unlocked transition emits an observation", t, func() {
		path := dbus.ObjectPath("/org/freedesktop/login1/session/_32")
		w := logindWatch{locked: map[dbus.ObjectPath]bool{path: false}}
		property := func(path dbus.ObjectPath, iface string, values map[string]dbus.Variant) *dbus.Signal {
			return &dbus.Signal{Path: path, Name: "org.freedesktop.DBus.Properties.PropertiesChanged",
				Body: []any{iface, values, []string{}}}
		}
		for _, sig := range []*dbus.Signal{
			property(path, loginSession, map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(false)}),
			property("/org/freedesktop/login1/session/other", loginSession, map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(false)}),
			property(path, "another.interface", map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(true)}),
			property(path, loginSession, map[string]dbus.Variant{"Active": dbus.MakeVariant(true)}),
			{Path: path, Name: loginSession + ".Unlock"},
		} {
			msg, err := w.observe(context.Background(), sig)
			So(err, ShouldBeNil)
			So(msg, ShouldBeNil)
			So(w.locked[path], ShouldBeFalse)
		}
		msg, err := w.observe(context.Background(), property(path, loginSession,
			map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(true)}))
		So(err, ShouldBeNil)
		So(msg, ShouldBeNil)
		unlock := property(path, loginSession, map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(false)})
		msg, err = w.observe(context.Background(), unlock)
		So(err, ShouldBeNil)
		So(msg["event"], ShouldEqual, "session.unlock")
		So(msg["session"], ShouldEqual, string(path))
		So(msg["instance"], ShouldNotBeEmpty)
		So(msg["observed_at"], ShouldBeGreaterThan, 0)
		duplicate, err := w.observe(context.Background(), unlock)
		So(err, ShouldBeNil)
		So(duplicate, ShouldBeNil)
		_, err = w.observe(context.Background(), property(path, loginSession,
			map[string]dbus.Variant{"LockedHint": dbus.MakeVariant(true)}))
		So(err, ShouldBeNil)
		next, err := w.observe(context.Background(), unlock)
		So(err, ShouldBeNil)
		So(next["instance"], ShouldNotEqual, msg["instance"])
		_, err = w.observe(context.Background(), &dbus.Signal{Name: loginManager + ".SessionRemoved", Body: []any{"2", path}})
		So(err, ShouldBeNil)
		So(w.locked, ShouldBeEmpty)
		_, err = w.observe(context.Background(), &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged"})
		So(err, ShouldNotBeNil)
		_, err = w.observe(context.Background(), nil)
		So(err, ShouldNotBeNil)
		PatchConvey("An invalidated lock hint is read from logind before detecting unlock", func() {
			w.conn = &dbus.Conn{}
			w.locked[path] = true
			Mock((*dbus.Object).CallWithContext).Return(&dbus.Call{Body: []any{dbus.MakeVariant(false)}}).Build()
			msg, err := w.observe(context.Background(), &dbus.Signal{
				Path: path, Name: "org.freedesktop.DBus.Properties.PropertiesChanged",
				Body: []any{loginSession, map[string]dbus.Variant{}, []string{"LockedHint"}},
			})
			So(err, ShouldBeNil)
			So(msg["event"], ShouldEqual, "session.unlock")
		})
		Convey("A malformed lock hint reports a fault without changing the last state", func() {
			w.locked[path] = true
			msg, err := w.observe(context.Background(), property(path, loginSession,
				map[string]dbus.Variant{"LockedHint": dbus.MakeVariant("false")}))
			So(err, ShouldNotBeNil)
			So(msg, ShouldBeNil)
			So(w.locked[path], ShouldBeTrue)
		})
	})
}
