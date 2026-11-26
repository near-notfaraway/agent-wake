package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestLaunchAgent(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent and plutil require macOS")
	}
	Convey("The isolated plist and launchctl lifecycle preserve ownership", t, func() {
		fixture := newFixture(t)
		dir := fixture.dir
		root, err := filepath.EvalSymlinks(filepath.Dir(dir))
		So(err, ShouldBeNil)
		So(os.Mkdir(dir, 0700), ShouldBeNil)
		var manifest, target string
		var loaded, partial, denyInspection bool
		var calls []string
		fake := func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			switch args[0] {
			case "print":
				if !loaded {
					return fmt.Sprintf("Could not find service %q in domain for user gui: test", filepath.Base(args[1])), errors.New("missing")
				}
				if denyInspection {
					return "Operation not permitted (sandbox)", errors.New("permission denied")
				}
				return fmt.Sprintf("\tpath = %s\n\tstate = running\n", manifest), nil
			case "bootstrap":
				manifest = args[2]
				loaded = true
				if partial {
					return "", errors.New("partial bootstrap")
				}
			case "bootout":
				So(args[1], ShouldEqual, target)
				loaded = false
			}
			return "", nil
		}
		start := []string{"--launch-agent-dir", root, "--trae-bin", fixture.bin, "--trae-home", root, "--trae-arg", "a&<b"}
		query := []string{"--launch-agent-dir", root}
		status, err := launchService("start", dir, start, fake)
		So(err, ShouldBeNil)
		target = status.Target
		So(status.Status, ShouldEqual, "running")
		So(manifest, ShouldStartWith, root+"/")
		plist, err := exec.Command("/usr/bin/plutil", "-lint", manifest).CombinedOutput()
		So(err, ShouldBeNil)
		So(string(plist), ShouldContainSubstring, "OK")
		raw, err := os.ReadFile(manifest)
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, "a&amp;&lt;b")
		So(string(raw), ShouldContainSubstring, "<key>KeepAlive</key>")
		info, err := os.Stat(manifest)
		So(err, ShouldBeNil)
		So(info.Mode().Perm(), ShouldEqual, 0600)
		status, err = launchService("status", dir, query, fake)
		So(err, ShouldBeNil)
		So(status.Status, ShouldEqual, "running")
		status, err = launchService("stop", dir, query, fake)
		So(err, ShouldBeNil)
		So(status.Status, ShouldEqual, "stopped")
		_, err = os.Stat(manifest)
		So(os.IsNotExist(err), ShouldBeTrue)
		partial = true
		_, err = launchService("start", dir, start, fake)
		So(err, ShouldNotBeNil)
		So(loaded, ShouldBeFalse)
		_, err = os.Stat(manifest)
		So(os.IsNotExist(err), ShouldBeTrue)
		So(strings.Join(calls, "\n"), ShouldContainSubstring, "bootout "+target)

		partial, denyInspection = false, true
		_, err = launchService("start", dir, start, fake)
		So(err, ShouldNotBeNil)
		So(err.Error(), ShouldContainSubstring, target)
		So(err.Error(), ShouldContainSubstring, manifest)
		So(err.Error(), ShouldContainSubstring, "could not be verified")
		So(loaded, ShouldBeTrue)
		_, err = os.Stat(manifest)
		So(err, ShouldBeNil)
		_, err = launchService("status", dir, query, fake)
		So(err, ShouldNotBeNil)
		denyInspection = false
		_, err = launchService("stop", dir, query, fake)
		So(err, ShouldBeNil)

		other := append(append([]string{}, query...), "--codex-bin", fixture.bin, "--codex-home", root,
			"--claude-bin", fixture.bin, "--claude-config-dir", root)
		status, err = launchService("start", dir, other, fake)
		So(err, ShouldBeNil)
		So(status.Status, ShouldEqual, "running")
		raw, err = os.ReadFile(manifest)
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, "<string>--codex-bin</string><string>"+fixture.bin+"</string>")
		So(string(raw), ShouldContainSubstring, "<string>--codex-home</string><string>"+root+"</string>")
		So(string(raw), ShouldContainSubstring, "<string>--claude-bin</string><string>"+fixture.bin+"</string>")
		So(string(raw), ShouldContainSubstring, "<string>--claude-config-dir</string><string>"+root+"</string>")
		So(string(raw), ShouldNotContainSubstring, "--trae-bin")
		status, err = launchService("stop", dir, query, fake)
		So(err, ShouldBeNil)
		So(status.Status, ShouldEqual, "stopped")
	})
}
