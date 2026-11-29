package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"agent-wake/internal/wake/command"
	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestWatch(t *testing.T) {
	PatchConvey("Condition and script checks share four slots without blocking the watcher", t, func() {
		db := testStore(t)
		defer db.Close()
		for i := 0; i < 8; i++ {
			cfg := conditionConfig(t)
			cfg.Trigger.Type = []string{"condition", "script"}[i%2]
			cfg.Trigger.IntervalSeconds = 10
			_, err := createTestEvent(db, cfg)
			So(err, ShouldBeNil)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{}, 16)
		release := make(chan struct{})
		injected := errors.New("worker storage failure")
		fail := false
		Mock(observeCommand).To(func(ctx context.Context, _ *store.Store, _ store.Event, _ func(string, error)) error {
			started <- struct{}{}
			select {
			case <-ctx.Done():
				return nil
			case <-release:
				if fail {
					return injected
				}
				return nil
			}
		}).Build()
		done := make(chan error, 1)
		go func() { done <- Watch(ctx, db.Store, discardReport) }()
		defer func() {
			cancel()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Error("watcher did not cancel its workers")
			}
		}()
		for i := 0; i < 4; i++ {
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("four checks did not start")
			}
		}
		select {
		case <-started:
			t.Error("more than four checks started concurrently")
		case <-time.After(350 * time.Millisecond):
		}
		PatchConvey("Cancellation remains prompt at capacity", func() {
			cancel()
			select {
			case err := <-done:
				So(err, ShouldBeNil)
				done <- err
			case <-time.After(time.Second):
				t.Error("cancellation blocked on capacity")
			}
		})
		PatchConvey("A storage failure remains visible at capacity", func() {
			fail = true
			close(release)
			select {
			case err := <-done:
				So(errors.Is(err, injected), ShouldBeTrue)
				done <- err
			case <-time.After(time.Second):
				t.Error("storage failure blocked on capacity")
			}
		})
		PatchConvey("Deferred checks run when slots become available", func() {
			close(release)
			for i := 0; i < 4; i++ {
				select {
				case <-started:
				case <-time.After(2 * time.Second):
					t.Fatal("deferred checks did not start")
				}
			}
		})
	})
	PatchConvey("Watcher reads do not load disabled events or history", t, func() {
		db := testStore(t)
		defer db.Close()
		_, err := db.raw.Exec(`INSERT INTO events(id,config,state) VALUES('disabled','broken','paused');
			DROP TABLE trigger_errors; DROP TABLE missed_schedules;`)
		So(err, ShouldBeNil)
		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		So(Watch(ctx, db.Store, discardReport), ShouldBeNil)
	})
	Convey("Watcher exit cancels and waits for running commands", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := config.Default()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "fixture", "repeat", "trae", t.TempDir()
		cfg.Trigger = config.TriggerConfig{Type: "condition", IntervalSeconds: 10, CommandConfig: config.CommandConfig{
			Command: "/bin/sh", Args: []string{"-c", "echo $$ > started; exec /bin/sleep 30"}, TimeoutSeconds: 30,
		}}
		_, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		exited := make(chan struct{})
		go func() {
			defer close(exited)
			done <- Watch(ctx, db.Store, discardReport)
		}()
		defer func() {
			cancel()
			select {
			case <-exited:
			case <-time.After(3 * time.Second):
				t.Error("watchTriggers did not exit after cleanup cancellation")
			}
		}()
		var pid int
		deadline := time.Now().Add(3 * time.Second)
		for pid == 0 {
			raw, err := os.ReadFile(filepath.Join(cfg.WorkDir, "started"))
			if err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			}
			if time.Now().After(deadline) {
				t.Fatal("trigger command did not start")
			}
			if pid == 0 {
				time.Sleep(10 * time.Millisecond)
			}
		}
		So(syscall.Kill(pid, 0), ShouldBeNil)
		stopped := func() error {
			select {
			case err := <-done:
				So(syscall.Kill(pid, 0), ShouldEqual, syscall.ESRCH)
				return err
			case <-time.After(2 * time.Second):
				t.Fatal("watchTriggers waited for the command instead of cancelling it before returning")
				return nil
			}
		}
		failed := func(reason string) {
			err := stopped()
			So(err, ShouldNotBeNil)
			So(err.Error(), ShouldContainSubstring, reason)
			So(ctx.Err(), ShouldBeNil)
			var value int
			So(db.raw.QueryRow(`SELECT 1`).Scan(&value), ShouldBeNil)
		}
		rejectErrors := func() {
			_, err := db.raw.Exec(`CREATE TRIGGER reject_trigger_error BEFORE INSERT ON trigger_errors
				BEGIN SELECT RAISE(ABORT,'trigger_error_injected'); END`)
			So(err, ShouldBeNil)
		}
		Convey("An event query failure cancels the pending command", func() {
			_, err := db.raw.Exec(`ALTER TABLE events RENAME TO unavailable_events`)
			So(err, ShouldBeNil)
			failed("no such table: events")
		})
		Convey("A file observation storage failure cancels the pending command", func() {
			rejectErrors()
			dir := t.TempDir()
			cfg.Trigger = config.TriggerConfig{Type: "file", Directory: dir, Glob: "*"}
			_, err := createTestEvent(db, cfg)
			So(err, ShouldBeNil)
			So(os.Remove(dir), ShouldBeNil)
			failed("trigger_error_injected")
		})
		Convey("A command result storage failure cancels the other pending command", func() {
			rejectErrors()
			cfg.Trigger.CommandConfig = config.CommandConfig{Command: "/bin/sh", Args: []string{"-c", "exit 2"}, TimeoutSeconds: 1}
			_, err := createTestEvent(db, cfg)
			So(err, ShouldBeNil)
			failed("trigger_error_injected")
		})
		Convey("Parent cancellation still returns without an error", func() {
			cancel()
			So(stopped(), ShouldBeNil)
		})
	})
}

func TestObserveCommand(t *testing.T) {
	Convey("Editing only the polling interval preserves an already-true condition", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := config.Default()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "fixture", "repeat", "trae", t.TempDir()
		cfg.Trigger = config.TriggerConfig{Type: "condition", CommandConfig: config.CommandConfig{Command: "/usr/bin/true", TimeoutSeconds: 1}, IntervalSeconds: 10}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"trigger":{"interval_seconds":20}}`), time.Now())
		So(err, ShouldBeNil)
		So(e.Config.Trigger.IntervalSeconds, ShouldEqual, 20)
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"trigger":{"command":"/usr/bin/true","args":["fixture"]}}`), time.Now())
		So(err, ShouldBeNil)
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[1].SourceID, ShouldEqual, "2")
	})
	Convey("Condition failures leave the last effective value and edge sequence intact", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := config.Config{Mode: "repeat", WorkDir: t.TempDir(), Trigger: config.TriggerConfig{Type: "condition"}}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		check := func(command string, args ...string) {
			e.Config.Trigger.CommandConfig = config.CommandConfig{Command: command, Args: args, TimeoutSeconds: 1}
			So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		}
		check("/usr/bin/true")
		check("/bin/sh", "-c", "exit 2")
		check("/usr/bin/true")
		check("/usr/bin/false")
		check("/bin/sleep", "5")
		check("/usr/bin/true")
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].SourceID, ShouldEqual, "1")
		So(items[1].SourceID, ShouldEqual, "2")
		got, err := db.GetEvent(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(got.TriggerError, ShouldEqual, context.DeadlineExceeded.Error())

	})
	Convey("Scripts accept data once, reject overrides, and distinguish no output from an error", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := config.Config{Mode: "repeat", WorkDir: t.TempDir(), Trigger: config.TriggerConfig{Type: "script"}}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		check := func(output string) {
			e.Config.Trigger.CommandConfig = config.CommandConfig{Command: "/usr/bin/printf", Args: []string{"%s", output}, TimeoutSeconds: 1}
			So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		}
		check("")
		check(`{"source_id":"data","args":["override"]}`)
		check(`{"source_id":"trailing"} {}`)
		check(`{"source_id":"data","context":{"label":"fixture"}}`)
		check(`{"source_id":"data"}`)
		e.Config.Trigger.CommandConfig = config.CommandConfig{Command: "/bin/sh", Args: []string{"-c", "exit 1"}, TimeoutSeconds: 1}
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		detail, err := db.GetExecution(context.Background(), items[0].ID)
		So(err, ShouldBeNil)
		So(string(detail.Context.Data), ShouldEqual, `{"label":"fixture"}`)
		var errors int
		So(db.raw.QueryRow(`SELECT count(*) FROM trigger_errors WHERE event_id=?`, e.ID).Scan(&errors), ShouldBeNil)
		So(errors, ShouldEqual, 3)
	})
}

func TestManageEventWorkDirConditionBaseline(t *testing.T) {
	Convey("A new work directory gets its own first-true condition edge", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := conditionConfig(t)
		next := t.TempDir()
		for _, dir := range []string{cfg.WorkDir, next} {
			So(os.WriteFile(filepath.Join(dir, "ready"), nil, 0600), ShouldBeNil)
		}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		raw, err := json.Marshal(map[string]string{"work_dir": next})
		So(err, ShouldBeNil)
		e, err = db.ManageEvent(e.ID, "update", raw, time.Now())
		So(err, ShouldBeNil)
		So(e.Config.WorkDir, ShouldEqual, next)
		So(observeCommand(context.Background(), db.Store, e, discardReport), ShouldBeNil)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[1].SourceID, ShouldEqual, "2")
	})
}

func TestScriptOutputLimit(t *testing.T) {
	Convey("Subprocess copying cannot bypass the script output limit", t, func() {
		var output limitedOutput
		err := command.Run(context.Background(), config.CommandConfig{Command: "/usr/bin/head",
			Args: []string{"-c", "65537", "/dev/zero"}, TimeoutSeconds: 3}, t.TempDir(), nil, &output)
		So(err, ShouldNotBeNil)
	})
}
