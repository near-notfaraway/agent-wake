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
