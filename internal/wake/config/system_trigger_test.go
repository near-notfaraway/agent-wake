package config

import (
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSystemTriggerValidate(t *testing.T) {
	Convey("Network restoration accepts no application identity or historical recovery", t, func() {
		trigger := SystemTrigger{Event: "network.online"}
		So(trigger.validate("Asia/Shanghai"), ShouldBeNil)
		So(trigger.Platform(), ShouldBeEmpty)
		So(trigger.Dedupe, ShouldEqual, "occurrence")
		So(trigger.OnStart, ShouldEqual, "ignore")
		for _, invalid := range []SystemTrigger{
			{Event: "network.online", BundleID: "org.example.App"},
			{Event: "network.online", Executable: "/bin/true"},
			{Event: "network.online", OnStart: "today"},
		} {
			So(invalid.validate("Asia/Shanghai"), ShouldNotBeNil)
		}
	})
}
