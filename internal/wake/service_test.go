package wake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"syscall"
	"testing"

	"agent-wake/internal/agent"
	"github.com/mattn/go-sqlite3"
	. "github.com/smartystreets/goconvey/convey"
)

func TestLogInternalError(t *testing.T) {
	Convey("Typed causes remain useful without exposing error payloads", t, func() {
		var output bytes.Buffer
		original := log.Writer()
		log.SetOutput(&output)
		defer log.SetOutput(original)
		_, exitErr := exec.Command("/bin/sh", "-c", "echo stderr-secret >&2; exit 7").Output()
		jsonErr := json.Unmarshal([]byte(`{"prompt":"secret",broken}`), new(any))
		for _, fixture := range []struct {
			err  error
			want string
		}{
			{fmt.Errorf("prompt-secret: %w", sqlite3.Error{Code: sqlite3.ErrConstraint, ExtendedCode: sqlite3.ErrConstraintTrigger}), "sqlite code=19 extended=1811"},
			{jsonErr, "invalid_json offset="},
			{exitErr, "command_exit code=7"},
			{fmt.Errorf("env-secret: %w", syscall.EACCES), "system errno="},
			{context.DeadlineExceeded, "deadline_exceeded"},
			{errors.New("token-secret"), "*errors.errorString"},
		} {
			output.Reset()
			logInternalError("fixture operation", fixture.err)
			So(output.String(), ShouldContainSubstring, fixture.want)
			So(output.String(), ShouldNotContainSubstring, "secret")
		}
		output.Reset()
		logInternalError("fixture operation", nil)
		logInternalError("fixture operation", context.Canceled)
		So(output.String(), ShouldBeEmpty)
	})
}

func TestServe(t *testing.T) {
	Convey("An isolated canceled service initializes and shuts down with its resources reusable", t, func() {
		dir := shortDataDir(t) + "/data"
		runners := Runners{TRAE: agent.TRAE{Path: "/bin/sh"}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		So(Serve(ctx, dir, runners, 0, nil), ShouldBeNil)
		So(Serve(ctx, dir, runners, 0, nil), ShouldBeNil)
		So(Serve(ctx, "relative", runners, 0, nil), ShouldNotBeNil)
		So(Serve(ctx, dir, Runners{}, 0, nil), ShouldNotBeNil)
		// Port zero keeps this test isolated; use an occupied loopback port to exercise startup cleanup.
		listener, err := listenHooks(0)
		So(err, ShouldBeNil)
		defer listener.Close()
		port := listener.Addr().(*net.TCPAddr).Port
		So(Serve(ctx, dir, runners, port, nil), ShouldNotBeNil)
		So(Serve(ctx, dir, runners, 0, nil), ShouldBeNil)
	})
}

func TestListenHooks(t *testing.T) {
	Convey("Hooks bind only IPv4 loopback and reject out-of-range ports", t, func() {
		listener, err := listenHooks(0)
		So(err, ShouldBeNil)
		defer listener.Close()
		So(listener.Addr().(*net.TCPAddr).IP.String(), ShouldEqual, "127.0.0.1")
		for _, port := range []int{-1, 65536} {
			_, err := listenHooks(port)
			So(err, ShouldNotBeNil)
		}
	})
}
