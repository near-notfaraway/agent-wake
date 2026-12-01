package wake

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

type unreadableBody struct{}

func (unreadableBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (unreadableBody) Close() error             { return nil }

func TestServiceHooks(t *testing.T) {
	Convey("Webhooks validate route, authorization, input and service state before committing", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := conditionConfig(t)
		cfg.Trigger = config.TriggerConfig{Type: "webhook", TokenHash: config.HashToken("secret")}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		s := &service{store: db.Store}
		request := func(method, path, token, body string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			if token != "" {
				r.Header.Set("Authorization", token)
			}
			w := httptest.NewRecorder()
			s.hooks(w, r)
			return w
		}
		path := "/v1/hooks/" + e.ID
		for _, tc := range []struct {
			name   string
			method string
			path   string
			auth   string
			body   string
			status int
		}{
			{"bad route", "POST", "/v1/hooks/not-an-id", "", "", 404},
			{"nonhex id", "POST", "/v1/hooks/" + strings.Repeat("z", 32), "", "", 404},
			{"method", "GET", path, "", "", 405},
			{"missing event", "POST", "/v1/hooks/" + strings.Repeat("0", 32), "Bearer secret", "", 404},
			{"missing auth", "POST", path, "", "", 401},
			{"wrong scheme", "POST", path, "Basic secret", "", 401},
			{"wrong token", "POST", path, "Bearer wrong", "", 401},
			{"bad json", "POST", path, "Bearer secret", "broken", 400},
			{"override", "POST", path, "Bearer secret", `{"source_id":"x","command":"override"}`, 400},
			{"oversize", "POST", path, "Bearer secret", strings.Repeat("x", MaxEventBytes+1), 413},
		} {
			Convey(tc.name, func() {
				w := request(tc.method, tc.path, tc.auth, tc.body)
				So(w.Code, ShouldEqual, tc.status)
				So(w.Header().Get("Content-Type"), ShouldEqual, "application/json")
				if tc.status == 405 {
					So(w.Header().Get("Allow"), ShouldEqual, "POST")
				}
			})
		}
		Convey("multiple authorization headers are rejected", func() {
			r := httptest.NewRequest("POST", path, strings.NewReader(`{"source_id":"x"}`))
			r.Header.Add("Authorization", "Bearer secret")
			r.Header.Add("Authorization", "Bearer secret")
			w := httptest.NewRecorder()
			s.hooks(w, r)
			So(w.Code, ShouldEqual, 401)
			So(w.Header().Get("WWW-Authenticate"), ShouldEqual, "Bearer")
		})
		Convey("an unreadable body is rejected", func() {
			r := httptest.NewRequest("POST", path, nil)
			r.Header.Set("Authorization", "Bearer secret")
			r.Body = unreadableBody{}
			w := httptest.NewRecorder()
			s.hooks(w, r)
			So(w.Code, ShouldEqual, http.StatusBadRequest)
		})
		Convey("an accepted delivery is deduplicated", func() {
			first := request("POST", path, "bearer secret", `{"source_id":"x","context":{"label":"ok"}}`)
			So(first.Code, ShouldEqual, 202)
			second := request("POST", path, "Bearer secret", `{"source_id":"x"}`)
			So(second.Code, ShouldEqual, 200)
			So(second.Body.String(), ShouldEqual, first.Body.String())
			executions, err := db.ListExecutions(context.Background(), e.ID)
			So(err, ShouldBeNil)
			So(executions, ShouldHaveLength, 1)
		})
		Convey("paused rules conflict", func() {
			_, err := db.ManageEvent(e.ID, "pause", nil, time.Now(), nil)
			So(err, ShouldBeNil)
			So(request("POST", path, "Bearer secret", `{"source_id":"x"}`).Code, ShouldEqual, 409)
		})
		Convey("closing rejects new deliveries", func() {
			s.closing = true
			So(request("POST", path, "Bearer secret", `{"source_id":"x"}`).Code, ShouldEqual, 503)
		})
		Convey("storage errors return service unavailable", func() {
			So(db.Close(), ShouldBeNil)
			So(request("POST", path, "Bearer secret", `{"source_id":"x"}`).Code, ShouldEqual, 503)
		})
	})
}
