package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestRunCommand(t *testing.T) {
	Convey("The child receives literal stdin and output streams stay separate", t, func() {
		cmd := exec.CommandContext(context.Background(), "/bin/sh", "-c", `cat; printf diagnostic >&2; exit 7`)
		out, stderr, err := runCommand(cmd, "$HOME\n'quoted'\n")
		So(out.buf.String(), ShouldEqual, "$HOME\n'quoted'\n")
		So(stderr.buf.String(), ShouldEqual, "diagnostic")
		So(err, ShouldNotBeNil)
		So(cmd.ProcessState.ExitCode(), ShouldEqual, 7)
		Convey("A missing executable returns a startup error without a process", func() {
			cmd := exec.CommandContext(context.Background(), t.TempDir()+"/missing")
			out, stderr, err := runCommand(cmd, "input")
			So(errors.Is(err, os.ErrNotExist), ShouldBeTrue)
			So(cmd.ProcessState, ShouldBeNil)
			So(out.buf.Len(), ShouldBeZeroValue)
			So(stderr.buf.Len(), ShouldBeZeroValue)
		})
	})
}

func TestSetupFailure(t *testing.T) {
	Convey("Only actionable filesystem failures ask for user intervention", t, func() {
		for _, err := range []error{os.ErrPermission, os.ErrNotExist, syscall.ENOTDIR} {
			So(setupFailure(fmt.Errorf("wrapped: %w", err), "setup"), ShouldResemble, outcome(NeedsUser, "setup"))
		}
		So(setupFailure(errors.New("disk full"), "setup"), ShouldResemble, outcome(Failed, "setup"))
	})
}

func TestPermissionDenied(t *testing.T) {
	Convey("Permission errors require the pinned complete diagnostic line", t, func() {
		So(permissionDenied([]byte("other\n  Error: Permission denied (os error 13)\r\n")), ShouldBeTrue)
		for _, line := range []string{"", "Permission denied", "prefix Error: Permission denied (os error 13)", "Error: Permission denied (os error 13) suffix"} {
			So(permissionDenied([]byte(line)), ShouldBeFalse)
		}
	})
}

func TestCaptureWrite(t *testing.T) {
	Convey("Capture drains all writes while retaining only the configured prefix", t, func() {
		c := &capture{limit: 4}
		n, err := c.Write([]byte("abcd"))
		So(n, ShouldEqual, 4)
		So(err, ShouldBeNil)
		So(c.truncated, ShouldBeFalse)
		n, err = c.Write([]byte("ef"))
		So(n, ShouldEqual, 2)
		So(err, ShouldBeNil)
		So(c.truncated, ShouldBeTrue)
		So(c.buf.String(), ShouldEqual, "abcd")
		n, err = c.Write(nil)
		So(n, ShouldBeZeroValue)
		So(err, ShouldBeNil)
	})
}
