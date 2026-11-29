package wake

import (
	"agent-wake/internal/wake/store"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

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

func TestWebhookAndNotification(t *testing.T) {
	Convey("Webhook data queues one execution; notification is committed separately with its outcome", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store}
		dir := t.TempDir()
		create := httptest.NewRecorder()
		s.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(fmt.Sprintf(
			`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"Fixture","work_dir":%q,
			 "trigger":{"type":"webhook","token":"fixture-token"},"notification":{"command":"/usr/bin/false"}}`, dir))))
		So(create.Code, ShouldEqual, 200)
		var registered struct {
			Data store.Event
		}
		So(json.Unmarshal(create.Body.Bytes(), &registered), ShouldBeNil)
		So(create.Body.String(), ShouldNotContainSubstring, "fixture-token")
		path := "/v1/hooks/" + registered.Data.ID
		post := func(token, data string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(data))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			s.hooks(w, r)
			return w
		}
		So(post("bad", `{"source_id":"s"}`).Code, ShouldEqual, 401)
		So(post("fixture-token", `{"source_id":"s","instructions":"override"}`).Code, ShouldEqual, 400)
		So(post("fixture-token", `{"source_id":"s","context":null}`).Code, ShouldEqual, 400)
		So(post("fixture-token", `{"source_id":"s","source_id":"x"}`).Code, ShouldEqual, 400)
		So(post("fixture-token", strings.Repeat(" ", 65537)).Code, ShouldEqual, 413)
		accepted := post("fixture-token", `{"source_id":"s","context":{"label":"ready"}}`)
		So(accepted.Code, ShouldEqual, 202)
		duplicate := post("fixture-token", `{"source_id":"s"}`)
		So(duplicate.Code, ShouldEqual, 200)
		So(duplicate.Body.String(), ShouldEqual, accepted.Body.String())
		now := time.Now()
		id, err := db.BeginAttempt(now, "fixture")
		So(err, ShouldBeNil)
		_, err = db.raw.Exec(`CREATE TRIGGER reject_notification BEFORE INSERT ON notifications
			BEGIN SELECT RAISE(ABORT,'notification rollback'); END`)
		So(err, ShouldBeNil)
		out := store.Result{Status: store.StatusCompleted, Summary: "saved", Artifacts: []string{"fixture.txt"}}
		So(db.FinishAttempt(id, now, out), ShouldNotBeNil)
		detail, err := db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "running")
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		_, err = db.raw.Exec(`DROP TRIGGER reject_notification`)
		So(err, ShouldBeNil)
		So(db.FinishAttempt(id, now, out), ShouldBeNil)
		for i := 0; i < 4; i++ {
			So(sendNotification(context.Background(), db.Store, now.Add(time.Duration(i)*6*time.Minute)), ShouldBeNil)
		}
		var count int
		var status string
		So(db.raw.QueryRow(`SELECT attempts,status FROM notifications WHERE execution_id=?`, id).Scan(&count, &status), ShouldBeNil)
		So(count, ShouldEqual, 4)
		So(status, ShouldEqual, "failed")
		detail, err = db.GetExecution(context.Background(), id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "completed")
		So(detail.Attempts, ShouldHaveLength, 1)
		_, err = db.BeginAttempt(now.Add(time.Hour), "fixture")
		So(err, ShouldEqual, sql.ErrNoRows)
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
