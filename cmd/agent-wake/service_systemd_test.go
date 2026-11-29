package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestSystemdLifecycle(t *testing.T) {
	bin := os.Getenv("AGENT_WAKE_SYSTEMD_BIN")
	if runtime.GOOS != "linux" || bin == "" {
		t.Skip("set AGENT_WAKE_SYSTEMD_BIN in an isolated Linux user session")
	}
	Convey("A systemd user service owns its configuration and is ready when start returns", t, func() {
		f := newFixture(t)
		f.cli = bin
		t.Cleanup(func() {
			out, err := f.command("service", "stop").CombinedOutput()
			if err != nil {
				t.Errorf("service cleanup: %v (%s)", err, out)
			}
		})
		// The executable path and runner argument both need literal systemd escaping.
		runner := filepath.Join(f.work, `TRAE fixture %n $HOME`)
		raw, err := os.ReadFile(f.bin)
		So(err, ShouldBeNil)
		const literal = `literal %n $HOME "quoted" \ value`
		script := strings.Replace(string(raw), "prompt=$(cat)", `[ "$3" = 'literal %n $HOME "quoted" \ value' ]`+"\nprompt=$(cat)", 1)
		So(os.WriteFile(runner, []byte(script), 0700), ShouldBeNil)
		start := []string{"service", "start", "--trae-bin", runner, "--trae-arg=" + literal}
		So(field(t, f.ok("", "service", "status"), "status"), ShouldEqual, "stopped")

		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		So(err, ShouldBeNil)
		defer listener.Close()
		port := strings.Split(listener.Addr().String(), ":")[1]
		_, err = f.call("", append(append([]string(nil), start...), "--webhook-port="+port)...)
		So(err, ShouldNotBeNil)
		So(field(t, f.ok("", "service", "status"), "status"), ShouldEqual, "stopped")

		first := f.ok("", start...)
		target := field(t, first, "target")
		So(field(t, first, "status"), ShouldEqual, "running")
		f.ok("", "event", "list")
		So(string(f.ok("", start...)), ShouldEqual, string(first))
		enabled, err := exec.Command("systemctl", "--user", "is-enabled", target).Output()
		So(err, ShouldBeNil)
		So(strings.TrimSpace(string(enabled)), ShouldEqual, "enabled")
		conflict, err := f.call("", append(append([]string(nil), start...), "--trae-arg=changed")...)
		So(err, ShouldNotBeNil)
		So(conflict.Error, ShouldNotBeNil)
		So(conflict.Error.Code, ShouldEqual, "conflict")

		pid := func() string {
			out, _ := exec.Command("systemctl", "--user", "show", "-p", "MainPID", "--value", target).Output()
			return strings.TrimSpace(string(out))
		}
		oldPID := pid()
		So(oldPID, ShouldNotBeBlank)
		So(oldPID, ShouldNotEqual, "0")
		out, err := exec.Command("systemctl", "--user", "kill", "--signal=KILL", "--kill-whom=main", target).CombinedOutput()
		if err != nil {
			t.Fatalf("kill service: %v (%s)", err, out)
		}
		waitUntil(t, 10*time.Second, func() bool {
			p := pid()
			if p == "" || p == "0" || p == oldPID {
				return false
			}
			_, err := f.call("", "event", "list")
			return err == nil
		})
		event := f.create(time.Now().Add(time.Second), "systemd fixture")
		f.waitExecution(event, "completed", time.Now().Add(10*time.Second))

		held := f.create(time.Now().Add(time.Second), "hold")
		execution := f.waitExecution(held, "running", time.Now().Add(10*time.Second))
		pidFile := filepath.Join(f.work, "child-pid")
		waitUntil(t, 5*time.Second, func() bool {
			_, err := os.Stat(filepath.Join(f.work, "ready"))
			return err == nil
		})
		rawPID, err := os.ReadFile(pidFile)
		So(err, ShouldBeNil)
		child, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
		So(err, ShouldBeNil)
		So(field(t, f.ok("", "service", "stop"), "status"), ShouldEqual, "stopped")
		So(syscall.Kill(child, 0), ShouldEqual, syscall.ESRCH)
		So(field(t, f.ok("", "service", "status"), "status"), ShouldEqual, "stopped")
		f.rejected("service_unavailable", "", "event", "list")
		So(field(t, f.ok("", start...), "status"), ShouldEqual, "running")
		detail := f.ok("", "execution", "get", field(t, execution, "execution_id"))
		So(string(detail), ShouldContainSubstring, `"reason":"service_interrupted"`)
		So(string(detail), ShouldNotContainSubstring, `"exit_unverified":true`)
	})
}
