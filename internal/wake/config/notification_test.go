package config

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestParseNotification(t *testing.T) {
	Convey("Notification objects keep strict fields and explicit command options", t, func() {
		Convey("Explicit options override defaults and retain canceled timing", func() {
			cfg, err := parseNotification([]byte(`{"command":"/usr/bin/true","args":["","--help"],"timeout_seconds":12,"when":["canceled"]}`))
			So(err, ShouldBeNil)
			So(cfg, ShouldResemble, &NotificationConfig{
				CommandConfig: CommandConfig{Command: "/usr/bin/true", Args: []string{"", "--help"}, TimeoutSeconds: 12},
				When:          []string{"canceled"},
			})
		})
		Convey("Unknown, duplicate and null fields remain invalid", func() {
			for _, raw := range []string{
				`{"command":"/usr/bin/true","extra":true}`,
				`{"command":"/usr/bin/true","command":"/usr/bin/false"}`,
				`{"command":"/usr/bin/true","when":null}`,
				`{"command":"/usr/bin/true","when":["completed",null]}`,
			} {
				cfg, err := parseNotification([]byte(raw))
				So(err, ShouldNotBeNil)
				So(cfg, ShouldBeNil)
			}
		})
	})
}
