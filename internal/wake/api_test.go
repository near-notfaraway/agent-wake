package wake

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

// storeFixture provides production operations and separate SQL access for fault injection.
type storeFixture struct {
	*store.Store         // Store used by the service.
	raw          *sql.DB // Connection used only to set up and inspect test data.
}

func testStore(t *testing.T) *storeFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wake.db")
	file, err := privateFile(path)
	So(err, ShouldBeNil)
	So(file.Close(), ShouldBeNil)
	db, err := store.Open(path)
	So(err, ShouldBeNil)
	raw, err := sql.Open("sqlite3", path+"?mode=rw&_foreign_keys=on&_busy_timeout=1000")
	So(err, ShouldBeNil)
	return &storeFixture{Store: db, raw: raw}
}

func (f *storeFixture) Close() error {
	return errors.Join(f.Store.Close(), f.raw.Close())
}

func createTestEvent(db *storeFixture, cfg config.Config) (store.Event, error) {
	return db.CreateEvent(cfg, time.Now())
}

func conditionConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Name, cfg.Instructions, cfg.Agent, cfg.Mode, cfg.WorkDir = "fixture", "task", "trae", "repeat", t.TempDir()
	cfg.Trigger = config.TriggerConfig{Type: "condition", IntervalSeconds: 10,
		CommandConfig: config.CommandConfig{Command: "/bin/test", Args: []string{"-f", "ready"}, TimeoutSeconds: 1}}
	return cfg
}

func TestServiceServeHTTP(t *testing.T) {
	Convey("The management API accepts each trigger type without returning the webhook token", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store}
		dir := t.TempDir()
		for _, trigger := range []string{
			`{"type":"schedule","cron":"30 1 * * *","timezone":"America/New_York"}`,
			fmt.Sprintf(`{"type":"file","directory":%q,"glob":"*.txt"}`, dir),
			`{"type":"webhook","token":"fixture-token"}`,
			`{"type":"condition","command":"/usr/bin/true"}`,
			`{"type":"script","command":"/usr/bin/true"}`,
		} {
			raw := fmt.Sprintf(`{"name":"fixture","mode":"repeat","dedupe_after_finish":true,
				"agent":"trae","instructions":"Print fixture","work_dir":%q,"trigger":%s,
				"notification":{"command":"/usr/bin/true"}}`, dir, trigger)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(raw)))
			So(w.Code, ShouldEqual, http.StatusOK)
			So(w.Body.String(), ShouldNotContainSubstring, "fixture-token")
		}
	})
	PatchConvey("Internal errors log a cause without logging request content or error text", t, func() {
		var output bytes.Buffer
		original := log.Writer()
		log.SetOutput(&output)
		defer log.SetOutput(original)
		Mock((*service).handle).Return(nil, errors.New("token-secret prompt-secret env-secret stderr-secret")).Build()
		w := httptest.NewRecorder()
		(&service{}).ServeHTTP(w, httptest.NewRequest("GET", "/events?token=token-secret", nil))
		So(w.Code, ShouldEqual, 500)
		So(output.String(), ShouldContainSubstring, "management request")
		So(output.String(), ShouldContainSubstring, "cause=*errors.errorString")
		So(output.String(), ShouldNotContainSubstring, "secret")
		So(w.Body.String(), ShouldNotContainSubstring, "secret")
	})
	Convey("The API maps errors to status codes without leaking storage diagnostics", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store}
		e, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		request := func(method, path, body string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			s.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
			return w
		}
		So(request("GET", "/event?id=missing", "").Code, ShouldEqual, 404)
		So(request("GET", "/unsupported", "").Code, ShouldEqual, 400)
		So(request("POST", "/event/resume?id="+e.ID, "").Code, ShouldEqual, 409)
		So(request("GET", "/executions", "").Code, ShouldEqual, 200)
		So(request("GET", "/execution?id=missing", "").Code, ShouldEqual, 404)
		So(request("POST", "/continue?id=missing", "").Code, ShouldEqual, 404)
		So(request("POST", "/stop?id=missing", "").Code, ShouldEqual, 404)
		s.closing = true
		So(request("POST", "/event/pause?id="+e.ID, "").Code, ShouldEqual, 503)
		So(db.Close(), ShouldBeNil)
		w := request("GET", "/events", "")
		So(w.Code, ShouldEqual, 500)
		So(w.Body.String(), ShouldContainSubstring, `"code":"internal"`)
		So(w.Body.String(), ShouldNotContainSubstring, "database")
	})
}

func TestServiceHandle(t *testing.T) {
	Convey("Cancelled HTTP reads pass cancellation to the store", t, func() {
		for _, path := range []string{"/event?id=missing", "/events", "/executions", "/execution?id=missing"} {
			Convey(path, func() {
				db := testStore(t)
				defer db.Close()
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				done := make(chan error, 1)
				go func() {
					_, err := (&service{store: db.Store}).handle(httptest.NewRequest("GET", path, nil).WithContext(ctx))
					done <- err
				}()
				select {
				case err := <-done:
					So(errors.Is(err, context.Canceled), ShouldBeTrue)
				case <-time.After(500 * time.Millisecond):
					t.Error("request cancellation did not release the read")
				}
			})
		}
	})
	Convey("Management routes preserve validation and shutdown ordering", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store, closing: true}
		cfg := config.Config{Mode: "once", Trigger: config.TriggerConfig{Type: "schedule", At: time.Now().Add(time.Hour)}}
		registered, err := db.CreateEvent(cfg, time.Now())
		So(err, ShouldBeNil)

		Convey("Body limits and stop arguments are checked before shutdown", func() {
			_, err := s.handle(httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(strings.Repeat(" ", MaxEventBytes+1))))
			So(err, ShouldResemble, &Problem{"invalid_argument", "event JSON is unreadable or exceeds 64 KiB"})
			_, err = s.handle(httptest.NewRequest(http.MethodPost, "/stop?confirm_exited=false", nil))
			So(err, ShouldResemble, &Problem{"invalid_argument", "confirm_exited must be true when supplied"})
		})
		Convey("Shutdown rejects all mutations before configuration parsing", func() {
			for _, route := range []string{"/events", "/event/update", "/event/pause", "/event/resume", "/event/cancel"} {
				_, err := s.handle(httptest.NewRequest(http.MethodPost, route+"?id="+registered.ID, strings.NewReader(`{"invalid":true}`)))
				So(err, ShouldResemble, &Problem{"service_unavailable", "service is shutting down"})
			}
			unchanged, err := db.GetEvent(context.Background(), registered.ID)
			So(err, ShouldBeNil)
			So(unchanged.Revision, ShouldEqual, registered.Revision)
			So(unchanged.Status, ShouldEqual, registered.Status)
		})
		Convey("Reads remain available during shutdown", func() {
			data, err := s.handle(httptest.NewRequest(http.MethodGet, "/event?id="+registered.ID, nil))
			So(err, ShouldBeNil)
			So(data.(store.Event).ID, ShouldEqual, registered.ID)
		})
		Convey("An update retains the stored configuration merge behavior", func() {
			s.closing = false
			raw := fmt.Sprintf(`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"fixture","work_dir":%q,
				"trigger":{"type":"webhook","token":"fixture-token"}}`, t.TempDir())
			data, err := s.handle(httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(raw)))
			So(err, ShouldBeNil)
			created := data.(store.Event)
			update := httptest.NewRequest(http.MethodPost, "/event/update?id="+created.ID, strings.NewReader(`{"instructions":"updated"}`))
			data, err = s.handle(update)
			So(err, ShouldBeNil)
			So(data.(store.Event).Config.Instructions, ShouldEqual, "updated")
			So(data.(store.Event).Config.Trigger.TokenHash, ShouldEqual, created.Config.Trigger.TokenHash)
		})
	})
}

func TestServiceSaveEvent(t *testing.T) {
	PatchConvey("New configuration parsing does not hold the shared service lock", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store}
		cfg := conditionConfig(t)
		Mock(config.Parse).To(func([]byte) (config.Config, error) {
			if !s.mu.TryLock() {
				return config.Config{}, errors.New("configuration parsed under service lock")
			}
			s.mu.Unlock()
			return cfg, nil
		}).Build()
		_, err := s.saveEvent(httptest.NewRequest("POST", "/events", strings.NewReader(`{}`)), "")
		So(err, ShouldBeNil)
		PatchConvey("Shutdown during parsing is checked again before committing", func() {
			Mock(config.Parse).To(func([]byte) (config.Config, error) {
				s.mu.Lock()
				s.closing = true
				s.mu.Unlock()
				return cfg, nil
			}).Build()
			_, err := s.saveEvent(httptest.NewRequest("POST", "/events", strings.NewReader(`{}`)), "")
			So(err, ShouldResemble, &Problem{"service_unavailable", "service is shutting down"})
			var count int
			So(db.raw.QueryRow(`SELECT count(*) FROM events`).Scan(&count), ShouldBeNil)
			So(count, ShouldEqual, 1)
		})
	})
}
