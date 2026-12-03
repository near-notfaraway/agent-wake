package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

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

type reply struct {
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

type fixture struct {
	t          *testing.T
	dir        string
	work       string
	bin        string
	cli        string
	foreground []string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	// Darwin's Unix socket address has room for only 103 path bytes.
	dir, err := os.MkdirTemp("/tmp", "wake-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "trae-fixture")
	script := `#!/bin/sh
set -eu
[ "$1" = exec ] && [ "$2" = --json ]
prompt=$(cat)
case "$prompt" in
  *hold*)
    printf '%s\n' "$$" > child-pid
    trap 'sleep 0.2; touch exited; exit 0' TERM
    touch ready
    while :; do sleep 0.03; done
    ;;
  *after-stop*) test -f exited ;;
  *followup-fixture*)
    case "$prompt" in *'Parent execution snapshot'*'"summary":"fixture"'*) ;; *) exit 2 ;; esac
    ;;
  *retry-fixture*)
    if [ ! -f retried ]; then
      touch retried
      printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"failed\",\"summary\":\"saved progress\",\"artifacts\":[]}"}}' '{"type":"turn.completed"}'
      exit 0
    fi
    case "$prompt" in *saved\ progress*) ;; *) exit 2 ;; esac
    ;;
  *continue-fixture*)
    if [ ! -f continued ]; then
      touch continued
      printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"needs_user\",\"summary\":\"fixture input\",\"artifacts\":[]}"}}' '{"type":"turn.completed"}'
      exit 0
    fi
    ;;
esac
case "$prompt" in *scheduled_at*source_id*|*source_id*scheduled_at*) ;; *) exit 2 ;; esac
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"completed\",\"summary\":\"fixture\",\"artifacts\":[]}"}}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return fixture{t: t, dir: filepath.Join(dir, "data"), work: work, bin: bin}
}

func (f fixture) command(args ...string) *exec.Cmd {
	f.t.Helper()
	args = append([]string{"--data-dir", f.dir}, args...)
	if f.cli != "" {
		return exec.Command(f.cli, args...)
	}
	bin, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(bin, append([]string{"-test.run=^TestMain$", "--"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	return cmd
}

func (f fixture) call(input string, args ...string) (reply, error) {
	f.t.Helper()
	cmd := f.command(append(args, "--json")...)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var res reply
	if decodeErr := json.Unmarshal(out, &res); decodeErr != nil {
		f.t.Fatalf("%v: expected JSON envelope, got %q (%v; stderr %q)", args, out, err, stderr.String())
	}
	return res, err
}

func (f fixture) ok(input string, args ...string) json.RawMessage {
	f.t.Helper()
	res, err := f.call(input, args...)
	if err != nil || res.Error != nil || len(res.Data) == 0 {
		f.t.Fatalf("%v: expected success, got %+v (%v)", args, res, err)
	}
	return res.Data
}

func (f fixture) rejected(code, input string, args ...string) {
	f.t.Helper()
	res, err := f.call(input, args...)
	if err == nil || res.Error == nil || res.Error.Code != code || len(res.Data) != 0 {
		f.t.Fatalf("%v: expected %s and nonzero, got %+v (%v)", args, code, res, err)
	}
}

func (f fixture) start() func(os.Signal) error {
	f.t.Helper()
	args := []string{"service", "foreground"}
	if f.bin != "" {
		args = append(args, "--trae-bin", f.bin)
	}
	cmd := f.command(append(args, f.foreground...)...)
	cmd.Env = append(cmd.Environ(), "TMPDIR="+filepath.Dir(f.dir))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	watchdog := time.AfterFunc(90*time.Second, func() { _ = cmd.Process.Kill() })
	stop := func(sig os.Signal) error {
		if cmd.ProcessState != nil {
			return nil
		}
		defer watchdog.Stop()
		if sig != nil {
			_ = cmd.Process.Signal(sig)
		}
		err := cmd.Wait()
		if err != nil {
			return fmt.Errorf("service wait: %w; %s", err, stderr.String())
		}
		return nil
	}
	f.t.Cleanup(func() {
		if err := stop(syscall.SIGTERM); err != nil {
			f.t.Error(err)
		}
	})
	waitUntil(f.t, 5*time.Second, func() bool {
		res, err := f.call("", "execution", "list")
		return err == nil && res.Error == nil
	})
	return stop
}

func waitUntil(t *testing.T, limit time.Duration, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met before deadline")
		}
		time.Sleep(40 * time.Millisecond)
	}
}

func (f fixture) event(at, instructions string) string {
	return fmt.Sprintf(`{"name":"once","mode":"once","agent":"trae","work_dir":%q,"instructions":%q,"trigger":{"type":"schedule","at":%q}}`, f.work, instructions, at)
}

func (f fixture) create(at time.Time, instructions string) string {
	f.t.Helper()
	return field(f.t, f.ok(f.event(at.Format(time.RFC3339Nano), instructions), "event", "create", "--file", "-"), "event_id")
}

func field(t *testing.T, data json.RawMessage, key string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	var val string
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(fields[key], &val) != nil || val == "" {
		t.Fatalf("missing nonempty %s in %s", key, data)
	}
	return val
}

func (f fixture) execution(eventID string) json.RawMessage {
	f.t.Helper()
	var items []json.RawMessage
	if err := json.Unmarshal(f.ok("", "execution", "list", "--event-id", eventID), &items); err != nil || len(items) > 1 {
		f.t.Fatalf("execution list: %s (%v)", items, err)
	}
	if len(items) == 1 {
		return items[0]
	}
	return nil
}

func (f fixture) waitExecution(eventID, status string, deadline time.Time) json.RawMessage {
	f.t.Helper()
	var item json.RawMessage
	waitUntil(f.t, time.Until(deadline), func() bool {
		item = f.execution(eventID)
		return item != nil && field(f.t, item, "status") == status
	})
	return item
}

func TestRunnerFlags(t *testing.T) {
	Convey("Service flags configure adapter locations but do not accept TRAE task options", t, func() {
		f := flags("fixture")
		var r wake.Runners
		runnerFlags(f, &r)
		So(f.Parse([]string{"--trae-bin=/trae", "--trae-home=/home",
			"--codex-bin=/codex", "--codex-home=/codex-home", "--claude-bin=/claude", "--claude-config-dir=/claude-home"}), ShouldBeNil)
		So(r.TRAE.Path, ShouldEqual, "/trae")
		So(r.TRAE.Home, ShouldEqual, "/home")
		So(r.Codex.Path, ShouldEqual, "/codex")
		So(r.Codex.Home, ShouldEqual, "/codex-home")
		So(r.Claude.Path, ShouldEqual, "/claude")
		So(r.Claude.ConfigDir, ShouldEqual, "/claude-home")
		So(f.Parse([]string{"--trae-arg=--ephemeral"}), ShouldNotBeNil)
	})
}

type failingInput struct{}

func (failingInput) Read([]byte) (int, error) { return 0, errors.New("read fixture") }

func TestRun(t *testing.T) {
	Convey("Commands validate inputs and send the intended private API request", t, func() {
		Convey("version lookup returns the defined version without service access", func() {
			for _, args := range [][]string{{"--version"}, {"--data-dir", "relative", "--version"}} {
				out, err := run(args, strings.NewReader(""))
				So(err, ShouldBeNil)
				raw, err := json.Marshal(out)
				So(err, ShouldBeNil)
				So(string(raw), ShouldEqual, `{"version":"1.0.1"}`)
			}
		})
		Convey("invalid arguments never need a running service", func() {
			for _, args := range [][]string{
				{"--unknown"}, {"--version", "event", "list"}, {"--data-dir", "relative", "event", "list"},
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

	t.Run("RunnerSelection", func(t *testing.T) {
		Convey("A service without TRAE routes each execution by its saved agent", t, func() {
			f := newFixture(t)
			f.rejected("invalid_argument", "", "service", "foreground")
			f.rejected("invalid_argument", "", "service", "foreground", "--claude-bin", "relative")
			f.rejected("invalid_argument", "", "service", "foreground", "--trae-bin", f.bin, "--codex-home", f.work)
			codex := filepath.Join(f.work, "codex fixture")
			claude := filepath.Join(f.work, "claude fixture")
			doubao := filepath.Join(f.work, "doubao fixture")
			So(os.WriteFile(codex, []byte(`#!/bin/sh
set -eu
[ "$1 $2 $3 $4 $5 $6 $8" = 'exec --json --skip-git-repo-check --model=fixture --ephemeral --output-schema -' ]
test -s "$7"
case "$(cat)" in *scheduled_at*"$TASK_MARKER"*|*"$TASK_MARKER"*scheduled_at*) ;; *) exit 2;; esac
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"completed\",\"summary\":\"codex fixture\",\"artifacts\":[]}"}}' '{"type":"turn.completed"}'
`), 0700), ShouldBeNil)
			So(os.WriteFile(claude, []byte(`#!/bin/sh
set -eu
[ "$1 $2 $3 $4 $5" = '-p --output-format stream-json --verbose --json-schema' ]
[ "$7 $8" = '--model=fixture --no-session-persistence' ]
case "$(cat)" in *scheduled_at*"$TASK_MARKER"*|*"$TASK_MARKER"*scheduled_at*) ;; *) exit 2;; esac
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"structured_output":{"status":"completed","summary":"claude fixture","artifacts":[]}}'
`), 0700), ShouldBeNil)
			So(os.WriteFile(doubao, []byte(`#!/bin/sh
set -eu
[ "$*" = '--model fixture --output-format json -p -' ]
case "$(cat)" in *scheduled_at*"$TASK_MARKER"*|*"$TASK_MARKER"*scheduled_at*) ;; *) exit 2;; esac
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":{"type":"text","content":"{\"status\":\"completed\",\"summary\":\"doubao fixture\",\"artifacts\":[]}"}}'
`), 0700), ShouldBeNil)
			t.Setenv("TASK_MARKER", "fixed local fixture")
			f.bin = ""
			f.foreground = []string{"--codex-bin", codex, "--claude-bin", claude, "--doubao-bin", doubao}
			f.start()
			at := time.Now().Add(1500 * time.Millisecond)
			names := []string{"codex", "claude", "doubao", "trae"}
			options := map[string]string{
				"codex":  `["--model=fixture","--ephemeral"]`,
				"claude": `["--model=fixture","--no-session-persistence"]`,
				"doubao": `["--model=fixture"]`,
			}
			ids := make([]string, 0, len(names))
			for _, name := range names {
				input := strings.Replace(f.event(at.Format(time.RFC3339Nano), "fixed local fixture"), `"agent":"trae"`, fmt.Sprintf(`"agent":%q`, name), 1)
				if args := options[name]; args != "" {
					input = strings.Replace(input, `"instructions":`, `"agent_args":`+args+`,"instructions":`, 1)
				}
				ids = append(ids, field(t, f.ok(input, "event", "create", "--file", "-"), "event_id"))
			}
			f.rejected("invalid_argument", `{"agent":"other"}`, "event", "update", ids[0], "--file", "-")
			for i, name := range names {
				want := "completed"
				if name == "trae" {
					want = "needs_user"
				}
				item := f.waitExecution(ids[i], want, at.Add(12*time.Second))
				executionID := field(t, item, "execution_id")
				raw := string(f.ok("", "execution", "get", executionID))
				So(raw, ShouldContainSubstring, fmt.Sprintf(`"agent":%q`, name))
				if name == "trae" {
					So(raw, ShouldContainSubstring, "runner_not_configured")
				} else {
					So(raw, ShouldContainSubstring, fmt.Sprintf(`"summary":"%s fixture"`, name))
					So(raw, ShouldContainSubstring, `"agent_args":`+options[name])
				}
			}
		})
	})

	t.Run("RecoveredCodexTurnDoesNotRetry", func(t *testing.T) {
		Convey("RecoveredCodexTurnDoesNotRetry", t, func() {
			f := newFixture(t)
			codex := filepath.Join(f.work, "codex-fixture")
			if err := os.WriteFile(codex, []byte(`#!/bin/sh
set -eu
cat >/dev/null
printf '%s\n' '{"type":"error","message":"stream disconnected before completion"}' \
  '{"type":"item.completed","item":{"type":"agent_message","text":"{\"status\":\"completed\",\"summary\":\"recovered fixture\",\"artifacts\":[]}"}}' \
  '{"type":"turn.completed"}'
`), 0700); err != nil {
				t.Fatal(err)
			}
			f.bin = ""
			f.foreground = []string{"--codex-bin", codex}
			f.start()
			at := time.Now().Add(time.Second)
			input := fmt.Sprintf(`{"name":"recovered","mode":"once","agent":"codex","work_dir":%q,
		"instructions":"recover fixture","retry_count":1,"retry_interval_seconds":60,
		"trigger":{"type":"schedule","at":%q}}`, f.work, at.Format(time.RFC3339Nano))
			eventID := field(t, f.ok(input, "event", "create", "--file", "-"), "event_id")
			var item json.RawMessage
			waitUntil(t, time.Until(at.Add(5*time.Second)), func() bool {
				item = f.execution(eventID)
				if item == nil {
					return false
				}
				status := field(t, item, "status")
				return status != "queued" && status != "running"
			})
			id := field(t, item, "execution_id")
			raw := f.ok("", "execution", "get", id)
			var detail struct {
				Status   string
				RetryAt  *time.Time `json:"retry_at"`
				Attempts []struct {
					Status string
				}
				Result struct {
					Status  string
					Summary string
				}
			}
			if err := json.Unmarshal(raw, &detail); err != nil {
				t.Fatal(err)
			}
			if detail.Status != "completed" || detail.RetryAt != nil ||
				len(detail.Attempts) != 1 || detail.Attempts[0].Status != "completed" ||
				detail.Result.Status != "completed" || detail.Result.Summary != "recovered fixture" {
				t.Fatalf("expected one completed attempt and no scheduled retry: %s", raw)
			}
		})
	})

	t.Run("OnceSchedule", func(t *testing.T) {
		Convey("OnceSchedule", t, func() {
			f := newFixture(t)
			f.rejected("service_unavailable", "", "execution", "list")
			stop := f.start()
			socket := filepath.Join(f.dir, "control.sock")
			var originalSocket os.FileInfo
			for file, mode := range map[string]os.FileMode{f.dir: os.ModeDir | 0700, socket: os.ModeSocket | 0600, filepath.Join(f.dir, "wake.db"): 0600} {
				info, err := os.Lstat(file)
				if err != nil || info.Mode() != mode {
					t.Fatalf("expected private mode %o for %s, got %v (%v)", mode, file, info, err)
				}
				if file == socket {
					originalSocket = info
				}
			}
			f.rejected("conflict", "", "service", "foreground", "--trae-bin", f.bin)
			if again, err := os.Lstat(socket); err != nil || !os.SameFile(originalSocket, again) {
				t.Fatalf("second service changed the listening socket: %v", err)
			}
			now := time.Now()
			at := now.Add(2 * time.Second).In(time.FixedZone("test offset", 8*3600))
			path := filepath.Join(f.work, "event.json")
			if err := os.WriteFile(path, []byte(f.event(at.Format(time.RFC3339Nano), "first")), 0600); err != nil {
				t.Fatal(err)
			}
			eventID := field(t, f.ok("", "event", "create", "--file", path), "event_id")
			item := f.waitExecution(eventID, "completed", at.Add(10*time.Second))
			id := field(t, item, "execution_id")
			detail := f.ok("", "execution", "get", id)
			for _, part := range []string{`"attempts":[`, `"instructions":"first"`, `"summary":"fixture"`, at.UTC().Format(time.RFC3339Nano)} {
				if !bytes.Contains(detail, []byte(part)) {
					t.Fatalf("execution detail lacks %q: %s", part, detail)
				}
			}
			missedAt := time.Now().Add(1300 * time.Millisecond)
			missedID := f.create(missedAt, "must not run")
			if err := stop(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Until(missedAt) + 50*time.Millisecond)
			f.start()
			if actual := f.ok("", "execution", "get", id); !bytes.Equal(actual, detail) {
				t.Fatalf("persisted execution changed after restart: %s", actual)
			}
			if actual := f.ok("", "event", "get", missedID); !bytes.Contains(actual, []byte(`"status":"missed"`)) ||
				!bytes.Contains(actual, []byte(`"next_at":null`)) || !bytes.Contains(actual, []byte(missedAt.UTC().Format(time.RFC3339Nano))) {
				t.Fatalf("expected persisted miss, got %s", actual)
			}
			if f.execution(missedID) != nil {
				t.Fatal("missed schedule was replayed")
			}
		})
	})

	t.Run("StopReleasesSlotAfterExit", func(t *testing.T) {
		Convey("StopReleasesSlotAfterExit", t, func() {
			f := newFixture(t)
			f.start()
			at := time.Now().Add(2 * time.Second)
			first := f.create(at, "hold")
			secondAt := at.Add(50 * time.Millisecond)
			otherWork := filepath.Join(filepath.Dir(f.dir), "other-work")
			if err := os.Mkdir(otherWork, 0700); err != nil {
				t.Fatal(err)
			}
			secondRaw := strings.Replace(f.event(secondAt.Format(time.RFC3339Nano), "hold"),
				fmt.Sprintf("%q", f.work), fmt.Sprintf("%q", otherWork), 1)
			second := field(t, f.ok(secondRaw, "event", "create", "--file", "-"), "event_id")
			third := f.create(secondAt.Add(50*time.Millisecond), "after-stop")
			waitUntil(t, 5*time.Second, func() bool {
				_, err := os.Stat(filepath.Join(f.work, "ready"))
				return err == nil
			})
			f.waitExecution(second, "running", secondAt.Add(10*time.Second))
			f.waitExecution(third, "queued", secondAt.Add(10*time.Second))
			id := field(t, f.execution(first), "execution_id")
			if actual := f.ok("", "execution", "stop", id); field(t, actual, "status") != "canceled" {
				t.Fatalf("stop did not return canceled: %s", actual)
			}
			if _, err := os.Stat(filepath.Join(f.work, "exited")); err != nil {
				t.Fatal("stop returned before the child could finish its TERM handler")
			}
			f.waitExecution(third, "completed", time.Now().Add(5*time.Second))
			f.rejected("conflict", "", "execution", "stop", id)
		})
	})

	t.Run("AbruptStopDoesNotReplayUnverifiedAttempt", func(t *testing.T) {
		Convey("AbruptStopDoesNotReplayUnverifiedAttempt", t, func() {
			f := newFixture(t)
			stop := f.start()
			id := f.create(time.Now().Add(2*time.Second), "hold")
			var pid int
			waitUntil(t, 5*time.Second, func() bool {
				_, err := os.Stat(filepath.Join(f.work, "ready"))
				if err != nil {
					return false
				}
				data, err := os.ReadFile(filepath.Join(f.work, "child-pid"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = fmt.Sscanf(string(data), "%d", &pid)
				return err == nil && pid > 0
			})
			t.Cleanup(func() {
				_ = syscall.Kill(pid, syscall.SIGTERM)
				waitUntil(t, 2*time.Second, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
			})
			var exit *exec.ExitError
			if err := stop(os.Kill); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("expected abrupt service death, got %v", err)
			}
			f.start()
			item := f.waitExecution(id, "unknown", time.Now().Add(2*time.Second))
			detail := f.ok("", "execution", "get", field(t, item, "execution_id"))
			if !bytes.Contains(detail, []byte(`"reason":"subprocess_exit_unverified"`)) ||
				!bytes.Contains(detail, []byte(`"finished_at":null`)) {
				t.Fatalf("missing recovery reason: %s", detail)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatalf("service restart signaled orphan fixture: %v", err)
			}
			f.rejected("conflict", "", "execution", "continue", field(t, item, "execution_id"))
			nextAt := time.Now().Add(2 * time.Second)
			next := f.create(nextAt, "independent fixture")
			f.waitExecution(next, "completed", nextAt.Add(3*time.Second))
		})
	})

	t.Run("EventAgentArgs", func(t *testing.T) {
		Convey("Event arguments reach TRAE and are saved with the execution", t, func() {
			f := newFixture(t)
			raw, err := os.ReadFile(f.bin)
			So(err, ShouldBeNil)
			script := strings.Replace(string(raw), "prompt=$(cat)", `
[ "$3 $4 $5 $6" = '--skip-git-repo-check --model=fixture --ephemeral --output-schema' ]
prompt=$(cat)`, 1)
			So(os.WriteFile(f.bin, []byte(script), 0700), ShouldBeNil)
			f.start()
			at := time.Now().Add(time.Second)
			rawEvent := strings.Replace(f.event(at.Format(time.RFC3339Nano), "test"), `"agent":"trae"`,
				`"agent":"trae","agent_args":["--model=fixture","--ephemeral"]`, 1)
			id := field(t, f.ok(rawEvent, "event", "create", "--file", "-"), "event_id")
			run := f.waitExecution(id, "completed", at.Add(3*time.Second))
			f.ok(`{"agent_args":[]}`, "event", "update", id, "--file", "-")
			got := f.ok("", "execution", "get", field(t, run, "execution_id"))
			So(string(got), ShouldContainSubstring, `"agent_args":["--model=fixture","--ephemeral"]`)
		})
	})

	t.Run("CreateRejectsUnsupportedAndNull", func(t *testing.T) {
		Convey("CreateRejectsUnsupportedAndNull", t, func() {
			f := newFixture(t)
			f.start()
			base := f.event(time.Now().Add(time.Hour).Format(time.RFC3339Nano), "test")
			for _, mutation := range []string{
				strings.Replace(base, `"name":"once"`, `"name":null`, 1),
				strings.Replace(base, `"name":"once"`, `"name":"once","retry_count":-1`, 1),
				strings.Replace(base, `"name":"once"`, `"name":"once","trae_args":[]`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"trae","agent_args":null`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"trae","agent_args":["--output-schema=/tmp/other"]`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"trae","agent_args":["--model","--json"]`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"doubao","agent_args":["--ephemeral"]`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"claude","agent_args":["--ephemeral"]`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"codex","agent_args":["--sandbox=danger-full-access"]`, 1),
				strings.Replace(base, `"trigger":{`, `"trigger":{"timezone":null,`, 1),
				strings.Replace(base, `"trigger":{`, `"trigger":{"cron":"* * * * *",`, 1),
				strings.Replace(base, `"trigger":{`, `"trigger":{"type":"schedule",`, 1),
				strings.Replace(base, `"mode":"once"`, `"mode":"repeat"`, 1),
				strings.Replace(base, `"agent":"trae"`, `"agent":"unsupported"`, 1),
				strings.Replace(base, `"name":"once"`, `"name":"once","attempt_timeout_seconds":null`, 1),
				strings.Replace(base, `"name":"once"`, `"name":"once","attempt_timeout_seconds":0`, 1),
				base + ` {}`,
			} {
				f.rejected("invalid_argument", mutation, "event", "create", "--file", "-")
			}
			f.rejected("not_found", "", "event", "get", "missing")
			f.rejected("not_found", "", "execution", "get", "missing")
		})
	})

	t.Run("QueuePolicy", func(t *testing.T) {
		Convey("Queue inspection and latest policy survive a real foreground service restart", t, func() {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			So(err, ShouldBeNil)
			addr, port := listener.Addr().String(), listener.Addr().(*net.TCPAddr).Port
			So(listener.Close(), ShouldBeNil)
			f := newFixture(t)
			f.cli = os.Getenv("AGENT_WAKE_BIN")
			f.foreground = []string{fmt.Sprintf("--webhook-port=%d", port)}
			stop := f.start()
			at := time.Now().Add(time.Second)
			for i := 0; i < 2; i++ {
				eventID := f.create(at, "hold")
				f.waitExecution(eventID, "running", time.Now().Add(5*time.Second))
				at = time.Now().Add(time.Second)
			}
			eventID := field(t, f.ok(fmt.Sprintf(`{"name":"latest","mode":"repeat","agent":"trae","work_dir":%q,
				"instructions":"Do not use tools or change files. Return only the result object: {\"status\":\"completed\",\"summary\":\"queue-latest-smoke\",\"artifacts\":[]}",
				"queue_policy":"latest","retry_count":0,"attempt_timeout_seconds":60,
				"trigger":{"type":"webhook","token":"fixture-token"}}`, f.work),
				"event", "create", "--file", "-"), "event_id")
			client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			post := func(source string, expected int) string {
				request, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/hooks/"+eventID,
					strings.NewReader(fmt.Sprintf(`{"source_id":%q}`, source)))
				So(err, ShouldBeNil)
				request.Header.Set("Authorization", "Bearer fixture-token")
				response, err := client.Do(request)
				So(err, ShouldBeNil)
				defer response.Body.Close()
				raw, err := io.ReadAll(response.Body)
				So(err, ShouldBeNil)
				So(response.StatusCode, ShouldEqual, expected)
				var result reply
				So(json.Unmarshal(raw, &result), ShouldBeNil)
				return field(t, result.Data, "execution_id")
			}
			first := post("first", http.StatusAccepted)
			second := post("second", http.StatusAccepted)
			So(post("second", http.StatusOK), ShouldEqual, second)
			type executionView struct {
				Status string `json:"status"`
				Queue  *struct {
					Reason         string `json:"reason"`
					WaitingSeconds int64  `json:"waiting_seconds"`
				} `json:"queue"`
				Attempts []json.RawMessage `json:"attempts"`
			}
			read := func(id string) executionView {
				var view executionView
				So(json.Unmarshal(f.ok("", "execution", "get", id), &view), ShouldBeNil)
				return view
			}
			So(read(first).Status, ShouldEqual, "superseded")
			So(read(first).Attempts, ShouldBeEmpty)
			pending := read(second)
			So(pending.Status, ShouldEqual, "queued")
			So(pending.Queue, ShouldNotBeNil)
			So(pending.Queue.Reason, ShouldEqual, "slots_full")
			So(pending.Queue.WaitingSeconds, ShouldBeGreaterThanOrEqualTo, 0)
			So(stop(syscall.SIGTERM), ShouldBeNil)
			limit := 5 * time.Second
			if trae := os.Getenv("AGENT_WAKE_QUEUE_TRAE_BIN"); trae != "" {
				if !filepath.IsAbs(trae) {
					t.Fatal("AGENT_WAKE_QUEUE_TRAE_BIN must be an absolute executable path")
				}
				f.bin, limit = trae, 65*time.Second
			}
			f.start()
			waitUntil(t, limit, func() bool {
				status := read(second).Status
				return status != "queued" && status != "running"
			})
			So(read(second).Status, ShouldEqual, "completed")
			if os.Getenv("AGENT_WAKE_QUEUE_TRAE_BIN") != "" {
				So(string(f.ok("", "execution", "get", second)), ShouldContainSubstring, `"summary":"queue-latest-smoke"`)
			}
			So(read(second).Attempts, ShouldHaveLength, 1)
			So(read(second).Queue, ShouldBeNil)
			So(read(first).Status, ShouldEqual, "superseded")
			var items []executionView
			So(json.Unmarshal(f.ok("", "execution", "list", "--event-id", eventID), &items), ShouldBeNil)
			So(items, ShouldHaveLength, 2)
			So(items[0].Status, ShouldEqual, "superseded")
			So(items[1].Status, ShouldEqual, "completed")
		})
	})

	t.Run("ForegroundWebhook", func(t *testing.T) {
		Convey("ForegroundWebhook", t, func() {
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr, port := l.Addr().String(), l.Addr().(*net.TCPAddr).Port
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			f := newFixture(t)
			f.foreground = []string{fmt.Sprintf("--webhook-port=%d", port)}
			stop := f.start()
			event := field(t, f.ok(fmt.Sprintf(`{"name":"hook","mode":"once","agent":"trae","work_dir":%q,
		"instructions":"record fixture","trigger":{"type":"webhook","token":"fixture-token"},
		"notification":{"command":"/usr/bin/false"}}`, f.work), "event", "create", "--file", "-"), "event_id")
			client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			post := func(route, token, payload string, expect int) string {
				t.Helper()
				r, err := http.NewRequest(http.MethodPost, "http://"+addr+route, strings.NewReader(payload))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer "+token)
				resp, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				raw, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != expect {
					t.Fatalf("expected %d, got %d: %s (%v)", expect, resp.StatusCode, raw, err)
				}
				return string(raw)
			}
			path := "/v1/hooks/" + event
			post("/events", "fixture-token", `{}`, 404)
			post(path, "invalid", `{"source_id":"first"}`, 401)
			post(path, "fixture-token", `{"source_id":"first","command":"/usr/bin/false"}`, 400)
			first := post(path, "fixture-token", `{"source_id":"first","context":{"label":"ready"}}`, 202)
			if second := post(path, "fixture-token", `{"source_id":"first"}`, 200); first != second {
				t.Fatalf("duplicate did not resolve the original execution: %s vs %s", first, second)
			}
			parent := field(t, f.waitExecution(event, "completed", time.Now().Add(4*time.Second)), "execution_id")
			waitUntil(t, 4*time.Second, func() bool {
				return bytes.Contains(f.ok("", "execution", "get", parent), []byte(`"status":"retry_wait"`))
			})
			if err := stop(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			f.start()
			detail := f.ok("", "execution", "get", parent)
			if !bytes.Contains(detail, []byte(`"send_attempts":1`)) || bytes.Contains(detail, []byte(`"number":2`)) {
				t.Fatalf("notification failure changed the Agent attempts after restart: %s", detail)
			}
			follow := field(t, f.ok(fmt.Sprintf(`{"name":"follow","mode":"once","agent":"trae","work_dir":%q,
		"instructions":"followup-fixture","parent_execution_id":%q,"retry_count":0,"trigger":{"type":"schedule","at":%q}}`,
				f.work, parent, time.Now().Add(time.Second).Format(time.RFC3339Nano)), "event", "create", "--file", "-"), "event_id")
			f.waitExecution(follow, "completed", time.Now().Add(4*time.Second))
			f.ok("", "event", "cancel", follow)
			if f.execution(event) == nil || field(t, f.execution(event), "status") != "completed" {
				t.Fatal("canceling a follow-up changed the parent")
			}
		})
	})

	t.Run("RetryAcrossRestart", func(t *testing.T) {
		Convey("RetryAcrossRestart", t, func() {
			f := newFixture(t)
			stop := f.start()
			at := time.Now().Add(2 * time.Second)
			raw := strings.Replace(f.event(at.Format(time.RFC3339Nano), "retry-fixture"),
				`"name":"once"`, `"name":"once","retry_count":1,"retry_interval_seconds":3`, 1)
			eventID := field(t, f.ok(raw, "event", "create", "--file", "-"), "event_id")
			item := f.waitExecution(eventID, "retry_wait", at.Add(5*time.Second))
			id := field(t, item, "execution_id")
			retryAt := field(t, item, "retry_at")
			if err := stop(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			f.start()
			if field(t, f.execution(eventID), "retry_at") != retryAt {
				t.Fatal("restart changed the original retry deadline")
			}
			f.waitExecution(eventID, "completed", at.Add(10*time.Second))
			detail := f.ok("", "execution", "get", id)
			if !bytes.Contains(detail, []byte(`"number":2`)) || !bytes.Contains(detail, []byte(`"summary":"saved progress"`)) {
				t.Fatalf("attempt history lost: %s", detail)
			}
		})
	})

	t.Run("ExecutionManagement", func(t *testing.T) {
		Convey("ExecutionManagement", t, func() {
			f := newFixture(t)
			f.start()
			at := time.Now().Add(2 * time.Second)
			id := f.create(at, "continue-fixture")
			if got := f.ok(`{"name":"changed","retry_count":0}`, "event", "update", id, "--file", "-"); !bytes.Contains(got, []byte(`"name":"changed"`)) {
				t.Fatalf("patch was not applied: %s", got)
			}
			f.rejected("invalid_argument", `{"mode":"once"}`, "event", "update", id, "--file", "-")
			f.rejected("invalid_argument", `{"notification":{}}`, "event", "update", id, "--file", "-")
			if got := f.ok("", "event", "list"); !bytes.Contains(got, []byte(id)) {
				t.Fatalf("event is missing from list: %s", got)
			}
			item := f.waitExecution(id, "needs_user", at.Add(5*time.Second))
			execID := field(t, item, "execution_id")
			f.ok(`{"instructions":"new instructions","agent":"codex"}`, "event", "update", id, "--file", "-")
			if got := f.ok("", "execution", "get", execID); !bytes.Contains(got, []byte(`"instructions":"continue-fixture"`)) ||
				!bytes.Contains(got, []byte(`"agent":"trae"`)) {
				t.Fatalf("registered execution did not keep its snapshot: %s", got)
			}
			f.ok("", "event", "cancel", id)
			f.ok("", "execution", "continue", execID)
			f.waitExecution(id, "completed", at.Add(8*time.Second))
			missedAt := time.Now().Add(2 * time.Second)
			missed := f.create(missedAt, "must not run")
			f.ok("", "event", "pause", missed)
			time.Sleep(time.Until(missedAt) + 350*time.Millisecond)
			f.ok("", "event", "resume", missed)
			if got := field(t, f.ok("", "event", "get", missed), "status"); got != "missed" || f.execution(missed) != nil {
				t.Fatalf("paused date should be missed, got %s", got)
			}
		})
	})

	t.Run("ScheduleRollback", func(t *testing.T) {
		Convey("ScheduleRollback", t, func() {
			sqlite, err := exec.LookPath("sqlite3")
			if err != nil {
				t.Skip("sqlite3 CLI is required for external fault injection")
			}
			f := newFixture(t)
			stop := f.start()
			at := time.Now().Add(1500 * time.Millisecond)
			f.create(at, "rollback")
			query := func(sql string) string {
				t.Helper()
				cmd := exec.Command(sqlite, "-cmd", ".timeout 2000", filepath.Join(f.dir, "wake.db"), sql)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("fixture query failed: %s (%v)", output, err)
				}
				return strings.TrimSpace(string(output))
			}
			query(`CREATE TRIGGER fixture_fail_consume BEFORE UPDATE OF next_at ON events
		WHEN NEW.next_at IS NULL AND EXISTS (SELECT 1 FROM executions)
		BEGIN SELECT RAISE(ABORT, 'fixture rollback'); END;`)
			waitUntil(t, 6*time.Second, func() bool {
				res, err := f.call("", "execution", "list")
				return err != nil && res.Error != nil && res.Error.Code == "service_unavailable"
			})
			if err := stop(nil); err == nil || !strings.Contains(err.Error(), "fixture rollback") {
				t.Fatalf("expected the injected write error, got %v", err)
			}
			if snapshot := query(`SELECT (SELECT count(*) FROM executions),
		(SELECT count(*) FROM attempts), (SELECT count(*) FROM events WHERE next_at IS NOT NULL);`); snapshot != "0|0|1" {
				t.Fatalf("registration/consumption did not roll back together: %s", snapshot)
			}
		})
	})

	t.Run("ForegroundShutdownWithUnreadResponse", func(t *testing.T) {
		Convey("ForegroundShutdownWithUnreadResponse", t, func() {
			sqlite, err := exec.LookPath("sqlite3")
			if err != nil {
				t.Skip("sqlite3 CLI is required to seed response history")
			}
			f := newFixture(t)
			stop := f.start()
			id := f.create(time.Now().Add(2*time.Second), "hold")
			waitUntil(t, 5*time.Second, func() bool {
				_, err := os.Stat(filepath.Join(f.work, "ready"))
				return err == nil
			})
			cmd := exec.Command(sqlite, "-cmd", ".timeout 2000", filepath.Join(f.dir, "wake.db"), `
		INSERT INTO executions(id,event_id,snapshot,scheduled_at,registered_at,status,source_id)
		WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<4096)
		SELECT 'fixture-'||n,'fixture-event-'||n,'{}','2026-01-01T00:00:00.000000000Z',
		  '2026-01-01T00:00:00.000000000Z','completed','2026-01-01T00:00:00Z' FROM seq;`)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("could not seed history: %s (%v)", out, err)
			}
			conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: filepath.Join(f.dir, "control.sock"), Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := fmt.Fprint(conn, "GET /executions HTTP/1.1\r\nHost: unix\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}

			finished := make(chan error, 1)
			go func() { finished <- stop(syscall.SIGTERM) }()
			select {
			case err := <-finished:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(4 * time.Second):
				conn.Close()
				<-finished
				t.Fatal("foreground shutdown waited for a client that never read its response")
			}
			if _, err := os.Stat(filepath.Join(f.work, "exited")); err != nil {
				t.Fatal("service returned without waiting for the child's TERM handler")
			}
			f.start()
			item := f.waitExecution(id, "retry_wait", time.Now().Add(2*time.Second))
			detail := f.ok("", "execution", "get", field(t, item, "execution_id"))
			if !bytes.Contains(detail, []byte(`"result":{"status":"unknown"`)) ||
				!bytes.Contains(detail, []byte(`"reason":"service_interrupted"`)) {
				t.Fatalf("shutdown did not record the interruption for retry: %s", detail)
			}
		})
	})

	t.Run("ScheduleLocalTime", func(t *testing.T) {
		Convey("ScheduleLocalTime", t, func() {
			f := newFixture(t)
			f.start()
			withZone := func(at string) string {
				return strings.Replace(f.event(at, "time zone"), `"type":"schedule"`, `"type":"schedule","timezone":"America/New_York"`, 1)
			}
			f.rejected("invalid_argument", withZone("2090-11-05T01:30:00"), "event", "create", "--file", "-")
			f.rejected("invalid_argument", withZone("2090-03-12T02:30:00"), "event", "create", "--file", "-")
			for input, expected := range map[string]string{
				"2090-01-05T09:30:00":       "2090-01-05T14:30:00Z",
				"2090-11-05T01:30:00-04:00": "2090-11-05T05:30:00Z",
			} {
				got := f.ok(withZone(input), "event", "create", "--file", "-")
				if field(t, got, "next_at") != expected || !bytes.Contains(got, []byte(`"timezone":"America/New_York"`)) {
					t.Fatalf("expected %s with original time zone, got %s", expected, got)
				}
			}
		})
	})

	t.Run("RealOnceSchedule", func(t *testing.T) {
		Convey("RealOnceSchedule", t, func() {
			bin, trae := os.Getenv("AGENT_WAKE_BIN"), os.Getenv("AGENT_WAKE_TRAE_BIN")
			if bin == "" && trae == "" {
				t.Skip("set AGENT_WAKE_BIN and AGENT_WAKE_TRAE_BIN to run the isolated real CLI smoke")
			}
			if !filepath.IsAbs(bin) || !filepath.IsAbs(trae) {
				t.Fatal("real smoke requires absolute paths for both CLI binaries")
			}
			f := newFixture(t)
			f.cli = bin
			t.Setenv("AGENT_WAKE_TRAE_SMOKE_EXECUTABLE", trae)
			if err := os.WriteFile(f.bin, []byte(`#!/bin/sh
set -eu
[ "$1" = exec ]
shift
exec "$AGENT_WAKE_TRAE_SMOKE_EXECUTABLE" exec --sandbox read-only --ignore-user-config --ignore-rules "$@"
`), 0700); err != nil {
				t.Fatal(err)
			}
			home := filepath.Join(filepath.Dir(f.dir), "trae-home")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			f.foreground = []string{"--trae-home", home}
			stop := f.start()
			at := time.Now().Add(time.Second)
			instructions := "Do not use tools, inspect files, or change anything. Return only the result object: " +
				`{"status":"completed","summary":"agent-wake-m2-smoke","artifacts":[]}`
			event := strings.Replace(f.event(at.Format(time.RFC3339Nano), instructions), `"mode":"once"`,
				`"mode":"once","attempt_timeout_seconds":60,"agent_args":["--ephemeral"]`, 1)
			eventID := field(t, f.ok(event, "event", "create", "--file", "-"), "event_id")
			var item json.RawMessage
			waitUntil(t, time.Until(at.Add(10*time.Second)), func() bool {
				item = f.execution(eventID)
				return item != nil
			})
			registered, err := time.Parse(time.RFC3339Nano, field(t, item, "registered_at"))
			if elapsed := registered.Sub(at); err != nil || elapsed < 0 || elapsed > 10*time.Second {
				t.Fatalf("registration delay %s, parse error %v", elapsed, err)
			}
			id := field(t, item, "execution_id")
			waitUntil(t, 65*time.Second, func() bool {
				item = f.execution(eventID)
				status := field(t, item, "status")
				return status != "queued" && status != "running"
			})
			var detail struct {
				Status   string
				Attempts []struct {
					Status     string
					FinishedAt *time.Time `json:"finished_at"`
				}
				Result struct {
					Status    string
					Reason    string
					Summary   string
					Artifacts []string
				}
			}
			saved := f.ok("", "execution", "get", id)
			if err := json.Unmarshal(saved, &detail); err != nil {
				t.Fatal("execution detail could not be decoded")
			}
			if detail.Status != "completed" || detail.Result.Status != "completed" || len(detail.Attempts) != 1 ||
				detail.Attempts[0].Status != "completed" || detail.Attempts[0].FinishedAt == nil ||
				detail.Result.Summary != "agent-wake-m2-smoke" || detail.Result.Artifacts == nil || len(detail.Result.Artifacts) != 0 {
				t.Fatalf("unexpected smoke outcome: execution=%s, result=%s, reason=%s, attempts=%d",
					detail.Status, detail.Result.Status, detail.Result.Reason, len(detail.Attempts))
			}
			if err := stop(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			f.start()
			if !bytes.Equal(saved, f.ok("", "execution", "get", id)) {
				t.Fatal("persisted real result changed after restart")
			}
			t.Logf("registration=%s after schedule; completed with one persisted attempt and unchanged result after restart", registered.Sub(at))
		})
	})
}
