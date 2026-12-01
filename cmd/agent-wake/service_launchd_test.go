package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestLaunchService(t *testing.T) {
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
		start := []string{"--launch-agent-dir", root, "--trae-bin", fixture.bin, "--trae-home", filepath.Join(root, "a&<b")}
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

func TestSystemLaunchctl(t *testing.T) {
	PatchConvey("Launchctl output and errors are returned through the command wrapper", t, func() {
		// Replace the subprocess creation so this test never calls the host's launchctl.
		Mock(exec.CommandContext).To(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			So(name, ShouldEqual, "/bin/launchctl")
			So(args, ShouldResemble, []string{"print", "fixture"})
			return exec.Command("/bin/sh", "-c", "printf fixture; exit 7")
		}).Build()
		out, err := systemLaunchctl("print", "fixture")
		So(out, ShouldEqual, "fixture")
		So(err, ShouldNotBeNil)
	})
}

func TestInspectJob(t *testing.T) {
	Convey("Loaded jobs must match the owned manifest path", t, func() {
		control := func(output string, err error) launchctl {
			return func(...string) (string, error) { return output, err }
		}
		state, err := inspectJob(control("path = /fixture\nstate = waiting\n", nil), "gui/1/job", "/fixture")
		So(err, ShouldBeNil)
		So(state, ShouldEqual, "loaded")
		_, err = inspectJob(control("path = /other\nstate = running\n", nil), "gui/1/job", "/fixture")
		So(err, ShouldNotBeNil)
		_, err = inspectJob(control("Operation not permitted", errors.New("denied")), "gui/1/job", "/fixture")
		So(err, ShouldNotBeNil)
		So(err.Error(), ShouldContainSubstring, "launchctl print failed")
	})
}

func TestLaunchPlist(t *testing.T) {
	Convey("Plist strings escape XML and reject invalid or multiline values", t, func() {
		raw, err := launchPlist("label", []string{"a&<b", "tab\tvalue"})
		So(err, ShouldBeNil)
		So(string(raw), ShouldContainSubstring, "a&amp;&lt;b")
		for _, value := range []string{"line\nbreak", "line\rbreak", "\x00", string([]byte{0xff}), "\ufffe", "\uffff"} {
			_, err := launchPlist(value, nil)
			So(err, ShouldNotBeNil)
			_, err = launchPlist("label", []string{value})
			So(err, ShouldNotBeNil)
		}
	})
}

func TestRemoveManifest(t *testing.T) {
	Convey("Plist removal checks the label and data directory", t, func() {
		dir := t.TempDir()
		path := filepath.Join(dir, "fixture.plist")
		raw, err := launchPlist("fixture", []string{"/bin/program", "--data-dir", "/data", "service", "foreground"})
		So(err, ShouldBeNil)
		So(publishManifest(path, raw), ShouldBeNil)
		So(removeManifest(path, "wrong", "/data"), ShouldNotBeNil)
		So(removeManifest(path, "fixture", "/other"), ShouldNotBeNil)
		So(removeManifest(path, "fixture", "/data"), ShouldBeNil)
		So(removeManifest(path, "fixture", "/data"), ShouldBeNil)
		So(os.WriteFile(path, []byte("not XML"), 0600), ShouldBeNil)
		So(removeManifest(path, "fixture", "/data"), ShouldNotBeNil)
	})
}

func TestAgentDirectory(t *testing.T) {
	Convey("Agent directories reject symlinks and shared write permissions", t, func() {
		dir := t.TempDir()
		So(os.Chmod(dir, 0700), ShouldBeNil)
		got, err := agentDirectory(dir, false)
		So(err, ShouldBeNil)
		want, err := filepath.EvalSymlinks(dir)
		So(err, ShouldBeNil)
		So(got, ShouldEqual, want)
		So(os.Chmod(dir, 0777), ShouldBeNil)
		_, err = agentDirectory(dir, false)
		So(err, ShouldNotBeNil)
		_, err = agentDirectory("relative", false)
		So(err, ShouldNotBeNil)
		_, err = agentDirectory(dir+"/missing", false)
		So(err, ShouldNotBeNil)
		home := t.TempDir()
		So(os.Mkdir(filepath.Join(home, "Library"), 0700), ShouldBeNil)
		t.Setenv("HOME", home)
		got, err = agentDirectory("", true)
		So(err, ShouldBeNil)
		want, err = filepath.EvalSymlinks(filepath.Join(home, "Library", "LaunchAgents"))
		So(err, ShouldBeNil)
		So(got, ShouldEqual, want)
	})
}
