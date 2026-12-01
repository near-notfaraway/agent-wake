package wake

import (
	"context"
	"errors"
	"testing"
	"time"

	"agent-wake/internal/agent"
	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/sleep"
	"agent-wake/internal/wake/store"
	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestServiceTick(t *testing.T) {
	Convey("The first tick after wake misses only through the callback boundary", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store}
		base := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
		woke := base.Add(time.Minute + 500*time.Millisecond)
		now := base.Add(2 * time.Minute)
		cfg := config.Config{Mode: "repeat", Trigger: config.TriggerConfig{Type: "schedule", Cron: "* * * * *", Timezone: "UTC"}}
		recurring, err := db.CreateEvent(cfg, base)
		So(err, ShouldBeNil)
		cfg.Mode, cfg.Trigger.Cron, cfg.Trigger.At = "once", "", woke
		before, err := db.CreateEvent(cfg, base)
		So(err, ShouldBeNil)
		cfg.Trigger.At = woke.Add(time.Nanosecond)
		after, err := db.CreateEvent(cfg, base)
		So(err, ShouldBeNil)
		sample := sleep.Sample{Native: true}
		tracker := sleep.NewTracker(sample)
		tick := func(wallNow func() time.Time) error {
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // Inspect durable registrations without dispatching an Agent.
			return s.tick(ctx, func() sleep.Sample { return sample }, wallNow, &tracker)
		}
		So(tick(func() time.Time {
			sample = sleep.Sample{Native: true, Generation: 2, Gap: time.Minute, WokeAt: woke}
			return base.Add(30 * time.Second)
		}), ShouldBeNil)
		unchanged, err := db.GetEvent(context.Background(), recurring.ID)
		So(err, ShouldBeNil)
		So(unchanged.MissedAt, ShouldBeNil)
		_, err = db.raw.Exec(`CREATE TRIGGER reject_awake_registration BEFORE INSERT ON executions
			BEGIN SELECT RAISE(ABORT,'awake registration rollback'); END`)
		So(err, ShouldBeNil)
		So(tick(func() time.Time { return now }), ShouldNotBeNil)
		unchanged, err = db.GetEvent(context.Background(), recurring.ID)
		So(err, ShouldBeNil)
		So(unchanged.MissedAt, ShouldBeNil)
		So(unchanged.NextAt.Equal(base.Add(time.Minute)), ShouldBeTrue)
		_, err = db.raw.Exec(`DROP TRIGGER reject_awake_registration`)
		So(err, ShouldBeNil)
		So(tick(func() time.Time { return now }), ShouldBeNil)
		recurring, err = db.GetEvent(context.Background(), recurring.ID)
		So(err, ShouldBeNil)
		So(recurring.MissedReason, ShouldEqual, "sleep")
		So(recurring.MissedAt.Equal(base.Add(time.Minute)), ShouldBeTrue)
		So(recurring.NextAt.Equal(base.Add(3*time.Minute)), ShouldBeTrue)
		before, err = db.GetEvent(context.Background(), before.ID)
		So(err, ShouldBeNil)
		So(before.Status, ShouldEqual, "missed")
		after, err = db.GetEvent(context.Background(), after.ID)
		So(err, ShouldBeNil)
		So(after.Status, ShouldEqual, "consumed")
		items, err := db.ListExecutions(context.Background(), "")
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].EventID, ShouldEqual, after.ID)
		So(items[0].ScheduledAt.Equal(woke.Add(time.Nanosecond)), ShouldBeTrue)
		So(items[1].EventID, ShouldEqual, recurring.ID)
		So(items[1].ScheduledAt.Equal(now), ShouldBeTrue)
		So(items[1].RegisteredAt.Equal(now), ShouldBeTrue)
	})
}

func TestServiceLoop(t *testing.T) {
	PatchConvey("The loop exits on cancellation, server errors, persistence errors and tick errors", t, func() {
		for _, source := range []string{"context", "server", "fatal", "tick"} {
			PatchConvey(source, func() {
				s := &service{fatal: make(chan error, 1)}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				ticks := make(chan time.Time, 1)
				serving := make(chan error, 1)
				injected := errors.New("loop fixture")
				switch source {
				case "context":
					cancel()
				case "server":
					serving <- injected
				case "fatal":
					s.fatal <- injected
				case "tick":
					Mock((*service).tick).Return(injected).Build()
					ticks <- time.Now()
				}
				monitor := sleep.Open()
				defer monitor.Close()
				err := s.loop(ctx, ticks, serving, monitor, &sleep.Tracker{})
				if source == "context" {
					So(err, ShouldBeNil)
				} else {
					So(errors.Is(err, injected), ShouldBeTrue)
				}
			})
		}
	})
}

func TestServiceDispatch(t *testing.T) {
	Convey("Dispatch reserves an attempt and releases its slot after saving the adapter result", t, func() {
		db := testStore(t)
		defer db.Close()
		s := &service{store: db.Store, boot: "fixture", active: make(map[string]*running), fatal: make(chan error, 2)}
		e, err := createTestEvent(db, conditionConfig(t))
		So(err, ShouldBeNil)
		now := time.Now()
		accepted, err := db.RegisterObserved(e, "dispatch", now, nil)
		So(err, ShouldBeNil)
		So(accepted, ShouldBeTrue)
		s.mu.Lock()
		err = s.dispatch(context.Background(), now)
		So(err, ShouldBeNil)
		var job *running
		for _, job = range s.active {
		}
		So(job, ShouldNotBeNil)
		s.mu.Unlock()
		select {
		case <-job.done:
		case <-time.After(3 * time.Second):
			t.Fatal("dispatched attempt did not finish")
		}
		So(job.err, ShouldBeNil)
		detail, err := db.GetExecution(context.Background(), job.id)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "needs_user")
		So(detail.Result.Reason, ShouldEqual, "runner_not_configured")
		s.mu.Lock()
		So(s.active, ShouldBeEmpty)
		s.mu.Unlock()
	})
}

func TestServiceRun(t *testing.T) {
	PatchConvey("Shutdown cancellation is unknown unless a durable user stop was requested", t, func() {
		for _, state := range []string{"shutdown", "stop", "write-error", "unrecognized-outcome"} {
			PatchConvey(state, func() {
				db := testStore(t)
				defer db.Close()
				now := time.Now()
				_, id := notificationFixture(t, db, now, "/usr/bin/true")
				s := &service{store: db.Store, active: make(map[string]*running), fatal: make(chan error, 2)}
				ctx, cancel := context.WithCancel(context.Background())
				job := &running{id: id, cancel: cancel, done: make(chan struct{})}
				s.active[id] = job
				out := agent.Outcome{Status: agent.Canceled}
				if state == "unrecognized-outcome" {
					out.Status = "future_runner_status"
				}
				Mock(Runners.run).Return(out).Build()
				if state == "stop" {
					_, err := db.raw.Exec(`UPDATE executions SET stop_requested=1 WHERE id=?`, id)
					So(err, ShouldBeNil)
				}
				if state == "write-error" {
					_, err := db.raw.Exec(`CREATE TRIGGER reject_finish BEFORE UPDATE OF finished_at ON attempts
						BEGIN SELECT RAISE(ABORT,'finish fixture'); END`)
					So(err, ShouldBeNil)
				}
				s.run(ctx, job, config.Config{Agent: "trae", WorkDir: "/work"}, "prompt")
				So(ctx.Err(), ShouldEqual, context.Canceled)
				select {
				case <-job.done:
				default:
					t.Fatal("completion channel was not closed")
				}
				if state == "write-error" {
					So(job.err, ShouldNotBeNil)
					So(s.closing, ShouldBeTrue)
					So(s.active[id], ShouldEqual, job)
					So((<-s.fatal).Error(), ShouldContainSubstring, "persist attempt outcome")
				} else {
					So(job.err, ShouldBeNil)
					So(s.active, ShouldBeEmpty)
					detail, err := db.GetExecution(context.Background(), id)
					So(err, ShouldBeNil)
					want := store.StatusUnknown
					if state == "stop" {
						want = store.StatusCanceled
					}
					So(detail.Result.Status, ShouldEqual, want)
					if state == "unrecognized-outcome" {
						So(detail.Result.Reason, ShouldEqual, "unrecognized_agent_status")
					}
				}
			})
		}
	})
}

func TestServiceManageExecution(t *testing.T) {
	PatchConvey("Active stops persist intent before cancellation and return the saved result", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		_, id := notificationFixture(t, db, now, "/usr/bin/true")
		s := &service{store: db.Store, active: make(map[string]*running), fatal: make(chan error, 2)}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		job := &running{id: id, cancel: cancel, done: make(chan struct{})}
		s.active[id] = job
		Mock(Runners.run).To(func(_ Runners, ctx context.Context, _ config.Config, _ string) agent.Outcome {
			<-ctx.Done()
			var stopped bool
			err := db.raw.QueryRow(`SELECT stop_requested FROM executions WHERE id=?`, id).Scan(&stopped)
			if err != nil || !stopped {
				return agent.Outcome{Status: agent.Failed, Reason: "stop_intent_missing"}
			}
			return agent.Outcome{Status: agent.Canceled}
		}).Build()
		go s.run(ctx, job, config.Config{Agent: "trae", WorkDir: "/work"}, "prompt")
		requestCtx, requestCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer requestCancel()
		detail, err := s.manageExecution(requestCtx, id, false, false)
		So(err, ShouldBeNil)
		So(detail.Status, ShouldEqual, "canceled")
		So(detail.Result.Reason, ShouldEqual, "canceled")
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		_, err = s.manageExecution(context.Background(), id, true, false)
		So(err, ShouldResemble, &Problem{"service_unavailable", "service is shutting down"})
	})
}
