package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCommandConfigValidate(t *testing.T) {
	Convey("Command arguments are literal strings and durations must fit time.Duration", t, func() {
		So((CommandConfig{Command: "/bin/sh", Args: []string{"", "$HOME"}, TimeoutSeconds: 1}).validate(), ShouldBeNil)
		for _, cfg := range []CommandConfig{
			{Command: "sh", TimeoutSeconds: 1}, {Command: "/bin/\x00", TimeoutSeconds: 1},
			{Command: "/bin/sh", Args: []string{"\x00"}, TimeoutSeconds: 1},
			{Command: "/bin/sh"}, {Command: "/bin/sh", TimeoutSeconds: int((1<<63-1)/time.Second) + 1},
		} {
			So(cfg.validate(), ShouldNotBeNil)
		}
	})
}

func TestParse(t *testing.T) {
	Convey("Queue policy defaults to all and latest requires a repeat event", t, func() {
		dir := t.TempDir()
		base := fmt.Sprintf(`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"Fixture","work_dir":%q,
			"trigger":{"type":"webhook","token":"fixture-token"}`, dir)
		for _, policy := range []string{"", `,"queue_policy":"all"`, `,"queue_policy":"latest"`} {
			cfg, err := Parse([]byte(base + policy + `}`))
			So(err, ShouldBeNil)
			raw, err := json.Marshal(cfg)
			So(err, ShouldBeNil)
			expected := "all"
			if policy == `,"queue_policy":"latest"` {
				expected = "latest"
			}
			So(string(raw), ShouldContainSubstring, `"queue_policy":"`+expected+`"`)
		}
		for _, policy := range []string{`""`, `"skip"`, `null`, `1`} {
			_, err := Parse([]byte(base + `,"queue_policy":` + policy + `}`))
			So(err, ShouldNotBeNil)
		}
		_, err := Parse([]byte(strings.Replace(base, `"mode":"repeat"`, `"mode":"once"`, 1) + `,"queue_policy":"latest"}`))
		So(err, ShouldNotBeNil)
	})
	Convey("Every trigger rejects non-contract fields and invalid values", t, func() {
		dir := t.TempDir()
		for _, trigger := range []string{
			`{"type":"schedule","cron":"*/5 * * * * *"}`,
			`{"type":"schedule","cron":"TZ=UTC 5 * * *"}`,
			`{"type":"schedule","cron":"* * * * *","timezone":"invalid"}`,
			`{"type":"webhook","token":"fixture token"}`,
			`{"type":"webhook","token":"fixture-token","command":"/usr/bin/true"}`,
			fmt.Sprintf(`{"type":"file","directory":%q,"glob":"../*.txt"}`, dir),
			`{"type":"condition","command":"true"}`,
			`{"type":"condition","command":"/usr/bin/true","args":[null]}`,
			`{"type":"script","command":"/usr/bin/true","timeout_seconds":0}`,
			`{"type":"script","command":"/usr/bin/true","interval_seconds":null}`,
		} {
			raw := fmt.Sprintf(`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"Fixture","work_dir":%q,"trigger":%s}`, dir, trigger)
			_, err := Parse([]byte(raw))
			So(err, ShouldNotBeNil)
		}
	})
}

func TestParseStored(t *testing.T) {
	Convey("Stored rules and snapshots created without a queue policy retain all triggers", t, func() {
		for _, raw := range []string{`{}`, `{"queue_policy":"latest"}`} {
			cfg, err := ParseStored(raw)
			So(err, ShouldBeNil)
			expected := "all"
			if raw != `{}` {
				expected = "latest"
			}
			So(cfg.QueuePolicy, ShouldEqual, expected)
		}
	})
}

func TestDecodeObject(t *testing.T) {
	Convey("Exact object decoding rejects duplicate keys, trailing JSON and null values", t, func() {
		for _, raw := range []string{`[]`, `{"x":1,"x":2}`, `{"y":1}`, `{"x":null}`, `{"x":1} {}`, `{"x":`} {
			var x int
			So(DecodeObject([]byte(raw), map[string]any{"x": &x}), ShouldNotBeNil)
		}
		var x int
		So(DecodeObject([]byte(`{"x":2}`), map[string]any{"x": &x}), ShouldBeNil)
		So(x, ShouldEqual, 2)
	})
}

func TestDecodeValue(t *testing.T) {
	Convey("Argument lists accept strings and reject null elements and scalars", t, func() {
		var args []string
		So(decodeValue(json.RawMessage(`["","literal"]`), &args), ShouldBeNil)
		So(args, ShouldResemble, []string{"", "literal"})
		for _, raw := range []string{`[null]`, `[1]`, `"not an array"`} {
			So(decodeValue(json.RawMessage(raw), &args), ShouldNotBeNil)
		}
	})
}

func TestMerge(t *testing.T) {
	Convey("Queue policy changes are validated without rewriting historical configuration", t, func() {
		cfg := Default()
		cfg.Name, cfg.Mode, cfg.Agent, cfg.Instructions = "fixture", "repeat", "trae", "fixture"
		cfg.Trigger = TriggerConfig{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}
		updated, err := Merge([]byte(`{"queue_policy":"latest"}`), cfg, true)
		So(err, ShouldBeNil)
		raw, err := json.Marshal(updated)
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, `"queue_policy":"latest"`)
		updated, err = Merge([]byte(`{"queue_policy":"all"}`), updated, true)
		So(err, ShouldBeNil)
		raw, err = json.Marshal(updated)
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, `"queue_policy":"all"`)
		cfg.Mode = "once"
		_, err = Merge([]byte(`{"queue_policy":"latest"}`), cfg, true)
		So(err, ShouldNotBeNil)
	})
	Convey("Notification updates preserve the saved configuration until validated", t, func() {
		cfg := Default()
		cfg.Name, cfg.Mode, cfg.Agent, cfg.Instructions = "fixture", "repeat", "trae", "fixture"
		cfg.WorkDir = t.TempDir() + "/missing"
		cfg.Trigger = TriggerConfig{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}
		saved := &NotificationConfig{CommandConfig: CommandConfig{Command: "/usr/bin/true", TimeoutSeconds: 15},
			When: []string{"canceled"}}
		cfg.Notification = saved

		Convey("Omitting notifications preserves them without revalidating saved paths", func() {
			updated, err := Merge([]byte(`{"instructions":"updated"}`), cfg, true)
			So(err, ShouldBeNil)
			So(updated.Notification, ShouldEqual, saved)
			So(updated.WorkDir, ShouldEqual, cfg.WorkDir)
			So(updated.Trigger, ShouldResemble, cfg.Trigger)
		})
		Convey("False removes notifications", func() {
			updated, err := Merge([]byte(`{"notification":false}`), cfg, true)
			So(err, ShouldBeNil)
			So(updated.Notification, ShouldBeNil)
		})
		Convey("A supplied object replaces options and uses the documented defaults", func() {
			updated, err := Merge([]byte(`{"notification":{"command":"/usr/bin/false"}}`), cfg, true)
			So(err, ShouldBeNil)
			So(updated.Notification.Command, ShouldEqual, "/usr/bin/false")
			So(updated.Notification.TimeoutSeconds, ShouldEqual, 30)
			So(updated.Notification.When, ShouldResemble, []string{"completed", "failed", "unknown", "needs_user"})
			So(updated.Notification.Args, ShouldBeNil)
		})
		Convey("Rejected updates do not replace the saved notification", func() {
			for _, tc := range []struct {
				raw     string
				message string
			}{
				{`{"notification":{"command":"relative"}}`, "notification: command must be an absolute path"},
				{`{"notification":{"command":"/usr/bin/true","args":[null]}}`, `notification: invalid value for "args"`},
				{`{"notification":{"command":"/usr/bin/true","when":["other"]}}`, `invalid notification timing "other"`},
				{`{"notification":{"command":"/usr/bin/true","when":[]}}`, "notification.when cannot be empty"},
				{`{"notification":{"command":"/usr/bin/true","timeout_seconds":0}}`, "notification: timeout_seconds must be a positive duration in seconds"},
			} {
				updated, err := Merge([]byte(tc.raw), cfg, true)
				So(err, ShouldNotBeNil)
				So(err.Error(), ShouldEqual, tc.message)
				So(updated.Notification, ShouldEqual, saved)
			}
		})
		Convey("Valid notification changes still validate a supplied trigger", func() {
			updated, err := Merge([]byte(`{"notification":false,"trigger":{"type":"schedule","cron":"invalid"}}`), cfg, true)
			So(err, ShouldNotBeNil)
			So(updated.Notification, ShouldBeNil)
			So(updated.Trigger, ShouldResemble, cfg.Trigger)
		})
		Convey("Creating a configuration still checks its work directory", func() {
			cfg.Trigger = TriggerConfig{Type: "schedule", At: time.Now().Add(time.Hour)}
			_, err := Merge([]byte(`{}`), cfg, false)
			So(err, ShouldNotBeNil)
			So(err.Error(), ShouldEqual, "work_dir must be an accessible directory")
		})
	})
}
