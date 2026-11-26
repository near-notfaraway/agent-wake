package wake

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agent-wake/internal/agent"
	. "github.com/smartystreets/goconvey/convey"
)

func TestTick(t *testing.T) {
	Convey("The first tick after wake misses only through the callback boundary", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{db: db}
		base := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		woke := base.Add(time.Minute + 500*time.Millisecond)
		now := base.Add(2 * time.Minute)
		cfg := Config{Mode: "repeat", Trigger: Schedule{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}}
		recurring, err := createEventAt(db, cfg, base)
		So(err, ShouldBeNil)
		cfg.Mode, cfg.Trigger.Cron, cfg.Trigger.At = "once", "", woke
		before, err := createEventAt(db, cfg, base)
		So(err, ShouldBeNil)
		cfg.Trigger.At = woke.Add(time.Nanosecond)
		after, err := createEventAt(db, cfg, base)
		So(err, ShouldBeNil)
		sample := powerSample{native: true}
		sleep := &schedulePower{last: sample}
		tick := func(wallNow func() time.Time) error {
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // Inspect durable registrations without dispatching an Agent.
			return s.tick(ctx, func() powerSample { return sample }, wallNow, sleep)
		}
		So(tick(func() time.Time {
			sample = powerSample{native: true, generation: 2, gap: time.Minute, wokeAt: woke}
			return base.Add(30 * time.Second)
		}), ShouldBeNil)
		unchanged, err := getEvent(db, recurring.ID)
		So(err, ShouldBeNil)
		So(unchanged.MissedAt, ShouldBeNil)
		_, err = db.Exec(`CREATE TRIGGER reject_awake_registration BEFORE INSERT ON executions
			BEGIN SELECT RAISE(ABORT,'awake registration rollback'); END`)
		So(err, ShouldBeNil)
		So(tick(func() time.Time { return now }), ShouldNotBeNil)
		unchanged, err = getEvent(db, recurring.ID)
		So(err, ShouldBeNil)
		So(unchanged.MissedAt, ShouldBeNil)
		So(unchanged.NextAt.Equal(base.Add(time.Minute)), ShouldBeTrue)
		_, err = db.Exec(`DROP TRIGGER reject_awake_registration`)
		So(err, ShouldBeNil)
		So(tick(func() time.Time { return now }), ShouldBeNil)
		recurring, err = getEvent(db, recurring.ID)
		So(err, ShouldBeNil)
		So(recurring.MissedReason, ShouldEqual, "sleep")
		So(recurring.MissedAt.Equal(base.Add(time.Minute)), ShouldBeTrue)
		So(recurring.NextAt.Equal(base.Add(3*time.Minute)), ShouldBeTrue)
		before, err = getEvent(db, before.ID)
		So(err, ShouldBeNil)
		So(before.Status, ShouldEqual, "missed")
		after, err = getEvent(db, after.ID)
		So(err, ShouldBeNil)
		So(after.Status, ShouldEqual, "consumed")
		items, err := listExecutions(db, "")
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].EventID, ShouldEqual, after.ID)
		So(items[0].ScheduledAt.Equal(woke.Add(time.Nanosecond)), ShouldBeTrue)
		So(items[1].EventID, ShouldEqual, recurring.ID)
		So(items[1].ScheduledAt.Equal(now), ShouldBeTrue)
		So(items[1].RegisteredAt.Equal(now), ShouldBeTrue)
	})
}

func TestCreateM4Events(t *testing.T) {
	Convey("The private management API accepts the approved M4 configurations", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{db: db}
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
		}
	})
}

func TestM4WebhookAndNotification(t *testing.T) {
	Convey("Webhook data queues one execution; notification is committed separately with its outcome", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{db: db}
		dir := t.TempDir()
		create := httptest.NewRecorder()
		s.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/events", strings.NewReader(fmt.Sprintf(
			`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"Fixture","work_dir":%q,
			 "trigger":{"type":"webhook","token":"fixture-token"},"notification":{"command":"/usr/bin/false"}}`, dir))))
		So(create.Code, ShouldEqual, 200)
		var registered struct{ Data event }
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
		id, err := beginAttempt(db, now, "fixture")
		So(err, ShouldBeNil)
		_, err = db.Exec(`CREATE TRIGGER reject_notification BEFORE INSERT ON notifications
			BEGIN SELECT RAISE(ABORT,'notification rollback'); END`)
		So(err, ShouldBeNil)
		out := result{Status: agent.Completed, Summary: "saved", Artifacts: []string{"fixture.txt"}}
		So(finishAttempt(db, id, now, out), ShouldNotBeNil)
		detail, err := getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "running")
		So(detail.Attempts[0].FinishedAt, ShouldBeNil)
		_, err = db.Exec(`DROP TRIGGER reject_notification`)
		So(err, ShouldBeNil)
		So(finishAttempt(db, id, now, out), ShouldBeNil)
		for i := 0; i < 4; i++ {
			So(sendNotification(context.Background(), db, now.Add(time.Duration(i)*6*time.Minute)), ShouldBeNil)
		}
		var count int
		var status string
		So(db.QueryRow(`SELECT attempts,status FROM notifications WHERE execution_id=?`, id).Scan(&count, &status), ShouldBeNil)
		So(count, ShouldEqual, 4)
		So(status, ShouldEqual, "failed")
		detail, err = getExecution(db, id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "completed")
		So(detail.Attempts, ShouldHaveLength, 1)
		_, err = beginAttempt(db, now.Add(time.Hour), "fixture")
		So(err, ShouldEqual, sql.ErrNoRows)
	})
}
