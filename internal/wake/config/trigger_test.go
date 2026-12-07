package config

import (
	"fmt"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestParseTrigger(t *testing.T) {
	Convey("Switching the trigger type resets fields and partial edits preserve its settings", t, func() {
		old := TriggerConfig{Type: "webhook", TokenHash: HashToken("old")}
		cfg, err := parseTrigger([]byte(`{"type":"condition","command":"/bin/true"}`), old, "repeat")
		So(err, ShouldBeNil)
		So(cfg.TokenHash, ShouldBeEmpty)
		So(cfg.IntervalSeconds, ShouldEqual, 300)
		So(cfg.TimeoutSeconds, ShouldEqual, 30)
		cfg, err = parseTrigger([]byte(`{"interval_seconds":20}`), cfg, "repeat")
		So(err, ShouldBeNil)
		So(cfg.Command, ShouldEqual, "/bin/true")
		So(cfg.IntervalSeconds, ShouldEqual, 20)
		cfg, err = parseTrigger([]byte(`{"token":"new"}`), old, "repeat")
		So(err, ShouldBeNil)
		So(cfg.TokenHash, ShouldEqual, HashToken("new"))
		_, err = parseTrigger([]byte(fmt.Sprintf(`{"type":"file","directory":%q,"glob":"*.txt"}`, t.TempDir())), TriggerConfig{}, "repeat")
		So(err, ShouldBeNil)
		Convey("System rules validate application identity, event, and recovery policy", func() {
			cfg, err := parseTrigger([]byte(`{"type":"system","event":"application.launch","bundle_id":"com.spotify.client","on_start":"today","dedupe":"day","timezone":"Asia/Shanghai"}`), TriggerConfig{}, "repeat")
			So(err, ShouldBeNil)
			_, err = parseTrigger([]byte(`{"event":"application.terminate"}`), cfg, "repeat")
			So(err, ShouldNotBeNil)
			for _, raw := range []string{
				`{"type":"system","event":"application.activate","bundle_id":"com.spotify.client"}`,
				`{"type":"system","event":"application.launch","bundle_id":"com.spotify.client","executable":"/bin/true"}`,
				`{"type":"system","event":"application.launch","bundle_id":"com.spotify.client","dedupe":"always"}`,
				`{"type":"system","event":"application.launch","bundle_id":"com.spotify.client","timezone":"Mars/Olympus"}`,
				`{"type":"system","event":"application.launch","executable":"/bin/true","on_start":"today"}`,
			} {
				_, err := parseTrigger([]byte(raw), TriggerConfig{}, "once")
				So(err, ShouldNotBeNil)
			}
		})
		Convey("Session unlock needs no application identity and cannot recover past unlocks", func() {
			cfg, err := parseTrigger([]byte(`{"type":"system","event":"session.unlock","dedupe":"day","timezone":"Asia/Shanghai"}`), TriggerConfig{}, "repeat")
			So(err, ShouldBeNil)
			So(cfg.OnStart, ShouldEqual, "ignore")
			So(cfg.Platform(), ShouldBeEmpty)
			for _, raw := range []string{
				`{"type":"system","event":"session.unlock","bundle_id":"com.spotify.client"}`,
				`{"type":"system","event":"session.unlock","executable":"/bin/true"}`,
				`{"type":"system","event":"session.unlock","on_start":"today"}`,
			} {
				_, err := parseTrigger([]byte(raw), TriggerConfig{}, "repeat")
				So(err, ShouldNotBeNil)
			}
		})
		Convey("System wake has no application identity or startup recovery", func() {
			cfg, err := parseTrigger([]byte(`{"type":"system","event":"system.wake","dedupe":"day"}`), TriggerConfig{}, "repeat")
			So(err, ShouldBeNil)
			So(cfg.Platform(), ShouldBeEmpty)
			So(cfg.OnStart, ShouldEqual, "ignore")
			for _, raw := range []string{
				`{"type":"system","event":"system.wake","bundle_id":"com.example.App"}`,
				`{"type":"system","event":"system.wake","executable":"/bin/true"}`,
				`{"type":"system","event":"system.wake","on_start":"today"}`,
			} {
				_, err := parseTrigger([]byte(raw), TriggerConfig{}, "repeat")
				So(err, ShouldNotBeNil)
			}
		})
		for _, raw := range []string{
			`[]`, `null`, `{"type":"other"}`, `{"type":"webhook"}`, `{"type":"webhook","token":"has space"}`,
			`{"type":"script","command":"/bin/sh","interval_seconds":0}`, `{"type":"file","directory":"/missing","glob":"*"}`,
			`{"type":"schedule","timezone":"Local","at":"2027-01-01T00:00:00Z"}`,
		} {
			_, err := parseTrigger([]byte(raw), TriggerConfig{}, "once")
			So(err, ShouldNotBeNil)
		}
	})
}

func TestHashToken(t *testing.T) {
	Convey("Tokens use a deterministic SHA256 digest", t, func() {
		So(HashToken("abc"), ShouldEqual, "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
		So(HashToken("abc"), ShouldNotEqual, HashToken("ABC"))
	})
}
