package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-wake/internal/wake"
	. "github.com/smartystreets/goconvey/convey"
)

func TestFlags(t *testing.T) {
	Convey("CLI parsing returns errors rather than exiting the process", t, func() {
		f := flags("fixture")
		So(f.ErrorHandling(), ShouldEqual, flag.ContinueOnError)
		So(f.Output(), ShouldEqual, io.Discard)
		So(f.Parse([]string{"--unknown"}), ShouldNotBeNil)
	})
}

func TestInvalid(t *testing.T) {
	Convey("Validation errors have an actionable envelope code", t, func() {
		So(invalid("message"), ShouldResemble, &wake.Problem{Code: "invalid_argument", Message: "message"})
	})
}

func TestValidID(t *testing.T) {
	Convey("IDs cannot be empty or mistaken for options", t, func() {
		So(validID("fixture"), ShouldBeTrue)
		So(validID(""), ShouldBeFalse)
		So(validID("--file"), ShouldBeFalse)
	})
}

func TestRunnerFlags(t *testing.T) {
	Convey("All adapter options and repeated TRAE arguments survive flag parsing", t, func() {
		f := flags("fixture")
		var r wake.Runners
		runnerFlags(f, &r)
		So(f.Parse([]string{"--trae-bin=/trae", "--trae-home=/home", "--trae-arg=--first", "--trae-arg=literal",
			"--codex-bin=/codex", "--codex-home=/codex-home", "--claude-bin=/claude", "--claude-config-dir=/claude-home"}), ShouldBeNil)
		So(r.TRAE.Path, ShouldEqual, "/trae")
		So(r.TRAE.Home, ShouldEqual, "/home")
		So(r.TRAE.Args, ShouldResemble, []string{"--first", "literal"})
		So(r.Codex.Path, ShouldEqual, "/codex")
		So(r.Codex.Home, ShouldEqual, "/codex-home")
		So(r.Claude.Path, ShouldEqual, "/claude")
		So(r.Claude.ConfigDir, ShouldEqual, "/claude-home")
	})
}

type failingInput struct{}

func (failingInput) Read([]byte) (int, error) { return 0, errors.New("read fixture") }

func TestRun(t *testing.T) {
	Convey("Commands validate inputs and send the intended private API request", t, func() {
		Convey("invalid arguments never need a running service", func() {
			for _, args := range [][]string{
				{"--unknown"}, {"--data-dir", "relative", "event", "list"},
				{"event"}, {"unknown", "command"}, {"event", "list", "extra"},
				{"event", "get"}, {"event", "get", "-invalid"}, {"event", "get", "x", "extra"},
				{"event", "create"}, {"event", "create", "--unknown"},
				{"event", "update"}, {"event", "update", "--file", "-"},
				{"execution", "list", "--unknown"}, {"execution", "list", "extra"},
				{"execution", "stop"}, {"execution", "stop", "id", "--wrong"},
				{"execution", "continue", "id", "--confirm-exited", "extra"},
				{"service", "foreground", "--webhook-port=-1"}, {"service", "foreground", "extra"},
			} {
				if len(args) > 0 && args[0] != "--unknown" && args[0] != "--data-dir" {
					args = append([]string{"--data-dir", "/tmp/wake-cli-unit"}, args...)
				}
				_, err := run(args, strings.NewReader("{}"))
				So(err, ShouldNotBeNil)
				var p *wake.Problem
				So(errors.As(err, &p), ShouldBeTrue)
				So(p.Code, ShouldEqual, "invalid_argument")
			}
		})
		Convey("routing and body forwarding", func() {
			var gotMethod, gotPath, gotBody string
			var gotQuery url.Values
			dir, err := os.MkdirTemp("/tmp", "wake-routing-ut-")
			So(err, ShouldBeNil)
			defer os.RemoveAll(dir)
			socket := filepath.Join(dir, "control.sock")
			listener, err := net.Listen("unix", socket)
			So(err, ShouldBeNil)
			So(os.Chmod(socket, 0600), ShouldBeNil)
			received := make(chan struct{}, 1)
			server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					w.WriteHeader(500)
					return
				}
				gotMethod, gotPath, gotBody, gotQuery = r.Method, r.URL.Path, string(body), r.URL.Query()
				received <- struct{}{}
				io.WriteString(w, `{"data":"response"}`)
			})}
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			defer func() {
				_ = server.Close()
				<-done
			}()
			for _, tc := range []struct {
				args   []string
				method string
				path   string
				query  url.Values
				body   string
			}{
				{[]string{"event", "create", "--file", "-"}, "POST", "/events", url.Values{}, "{}"},
				{[]string{"event", "update", "e", "--file", "-"}, "POST", "/event/update", url.Values{"id": {"e"}}, "{}"},
				{[]string{"event", "get", "e"}, "GET", "/event", url.Values{"id": {"e"}}, ""},
				{[]string{"event", "list"}, "GET", "/events", url.Values{}, ""},
				{[]string{"event", "pause", "e"}, "POST", "/event/pause", url.Values{"id": {"e"}}, ""},
				{[]string{"event", "resume", "e"}, "POST", "/event/resume", url.Values{"id": {"e"}}, ""},
				{[]string{"event", "cancel", "e"}, "POST", "/event/cancel", url.Values{"id": {"e"}}, ""},
				{[]string{"execution", "get", "x"}, "GET", "/execution", url.Values{"id": {"x"}}, ""},
				{[]string{"execution", "list", "--event-id", "e"}, "GET", "/executions", url.Values{"event_id": {"e"}}, ""},
				{[]string{"execution", "stop", "x"}, "POST", "/stop", url.Values{"id": {"x"}}, ""},
				{[]string{"execution", "continue", "x", "--confirm-exited"}, "POST", "/continue", url.Values{"id": {"x"}, "confirm_exited": {"true"}}, ""},
			} {
				out, err := run(append([]string{"--data-dir", dir}, tc.args...), strings.NewReader("{}"))
				So(err, ShouldBeNil)
				<-received
				So(string(out.(json.RawMessage)), ShouldEqual, `"response"`)
				So(gotMethod, ShouldEqual, tc.method)
				So(gotPath, ShouldEqual, tc.path)
				So(gotQuery.Encode(), ShouldEqual, tc.query.Encode())
				So(gotBody, ShouldEqual, tc.body)
			}
			path := filepath.Join(t.TempDir(), "input.json")
			So(os.WriteFile(path, []byte(`{"fixture":true}`), 0600), ShouldBeNil)
			_, err = run([]string{"--data-dir", dir, "event", "create", "--file", path}, failingInput{})
			So(err, ShouldBeNil)
			<-received
			So(gotBody, ShouldEqual, `{"fixture":true}`)
		})
		Convey("unreadable and oversized inputs are rejected", func() {
			args := []string{"--data-dir", "/tmp/wake-cli-unit", "event", "create", "--file", "-"}
			_, err := run(args, failingInput{})
			So(err, ShouldNotBeNil)
			_, err = run(args, strings.NewReader(strings.Repeat(" ", wake.MaxEventBytes+1)))
			So(err, ShouldNotBeNil)
			args[len(args)-1] = t.TempDir() + "/missing.json"
			_, err = run(args, strings.NewReader("{}"))
			So(err, ShouldNotBeNil)
		})
	})
}
