package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCLIHelp(t *testing.T) {
	Convey("Help works without a configured or running service", t, func() {
		bin, err := os.Executable()
		So(err, ShouldBeNil)
		for _, tc := range []struct {
			args []string
			want string
		}{
			{nil, "event"},
			{[]string{"--help"}, "--data-dir"},
			{[]string{"-h"}, "execution"},
			{[]string{"help", "service"}, "foreground"},
			{[]string{"event", "--help"}, "create|update"},
			{[]string{"--data-dir", "relative", "service", "start", "--help"}, "--codex-bin"},
			{[]string{"event", "update", "evt", "-h"}, "--file"},
			{[]string{"execution", "stop", "--help"}, "--confirm-exited"},
		} {
			out, err := exec.Command(bin, append([]string{"-test.run=^TestCLIProcess$", "--"}, tc.args...)...).CombinedOutput()
			So(err, ShouldBeNil)
			So(string(out), ShouldStartWith, "Usage:")
			So(string(out), ShouldContainSubstring, tc.want)
		}

		out, err := exec.Command(bin, "-test.run=^TestCLIProcess$", "--", "event", "create", "--help", "--json").Output()
		So(err, ShouldBeNil)
		var envelope struct {
			Data struct {
				Usage string
			}
		}
		So(json.Unmarshal(out, &envelope), ShouldBeNil)
		So(envelope.Data.Usage, ShouldStartWith, "Usage:")
		So(envelope.Data.Usage, ShouldContainSubstring, "--file")

		out, err = exec.Command(bin, "-test.run=^TestCLIProcess$", "--", "--data-dir", "/tmp/aw-help", "event", "create", "--file", "--help", "--json").Output()
		So(err, ShouldNotBeNil)
		So(string(out), ShouldContainSubstring, `"code":"invalid_argument"`)
	})
}

func TestUsage(t *testing.T) {
	Convey("Every supported help topic returns usage without accessing service state", t, func() {
		for _, topic := range [][]string{
			nil, {"service"}, {"event"}, {"execution"}, {"service", "start"}, {"service", "stop"},
			{"service", "status"}, {"service", "foreground"}, {"event", "create"}, {"event", "update"},
			{"event", "get"}, {"event", "list"}, {"event", "pause"}, {"event", "resume"}, {"event", "cancel"},
			{"execution", "get"}, {"execution", "list"}, {"execution", "continue"}, {"execution", "stop"},
		} {
			out, err := usage(topic)
			So(err, ShouldBeNil)
			So(out.(helpOutput).Usage, ShouldStartWith, usagePrefix)
		}
		_, err := usage([]string{"unsupported"})
		So(err, ShouldNotBeNil)
	})
}

func TestHelpRequested(t *testing.T) {
	Convey("Help is recognized only in flag positions", t, func() {
		for _, args := range [][]string{{"-h"}, {"id", "--help"}, {"--confirm-exited", "-h"}, {"--file=value", "--help"}} {
			So(helpRequested(args), ShouldBeTrue)
		}
		for _, args := range [][]string{nil, {"--file", "--help"}, {"--trae-arg", "-h"}, {"--", "--help"}} {
			So(helpRequested(args), ShouldBeFalse)
		}
	})
}
