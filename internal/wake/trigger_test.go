package wake

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestScriptOutputLimit(t *testing.T) {
	Convey("Subprocess copying cannot bypass the script output limit", t, func() {
		var output limitedOutput
		err := runCommand(context.Background(), commandConfig{Command: "/usr/bin/head",
			Args: []string{"-c", "65537", "/dev/zero"}, TimeoutSeconds: 3}, t.TempDir(), nil, &output)
		So(err, ShouldNotBeNil)
	})
}

func TestObserveCommand(t *testing.T) {
	Convey("Editing only the polling interval preserves an already-true condition", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := defaultConfig()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "fixture", "repeat", "trae", t.TempDir()
		cfg.Trigger = Schedule{Type: "condition", commandConfig: commandConfig{Command: "/usr/bin/true", TimeoutSeconds: 1}, IntervalSeconds: 10}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		So(observeCommand(context.Background(), db, e), ShouldBeNil)
		e, err = manageEvent(db, e.ID, "update", []byte(`{"trigger":{"interval_seconds":20}}`), time.Now())
		So(err, ShouldBeNil)
		So(e.Config.Trigger.IntervalSeconds, ShouldEqual, 20)
		So(observeCommand(context.Background(), db, e), ShouldBeNil)
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		e, err = manageEvent(db, e.ID, "update", []byte(`{"trigger":{"command":"/usr/bin/true","args":["fixture"]}}`), time.Now())
		So(err, ShouldBeNil)
		So(observeCommand(context.Background(), db, e), ShouldBeNil)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[1].SourceID, ShouldEqual, "2")
	})
	Convey("Condition failures leave the last effective value and edge sequence intact", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := Config{Mode: "repeat", WorkDir: t.TempDir(), Trigger: Schedule{Type: "condition"}}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		check := func(command string, args ...string) {
			e.Config.Trigger.commandConfig = commandConfig{command, args, 1}
			So(observeCommand(context.Background(), db, e), ShouldBeNil)
		}
		check("/usr/bin/true")
		check("/bin/sh", "-c", "exit 2")
		check("/usr/bin/true")
		check("/usr/bin/false")
		check("/bin/sleep", "5")
		check("/usr/bin/true")
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		So(items[0].SourceID, ShouldEqual, "1")
		So(items[1].SourceID, ShouldEqual, "2")
		got, err := getEvent(db, e.ID)
		So(err, ShouldBeNil)
		So(got.TriggerError, ShouldEqual, context.DeadlineExceeded.Error())

		So(recordCondition(db, e, time.Now(), false), ShouldBeNil)
		_, err = db.Exec(`CREATE TRIGGER fail_condition BEFORE UPDATE OF condition_value ON events
			WHEN NEW.condition_value=1 BEGIN SELECT RAISE(ABORT,'condition rollback'); END`)
		So(err, ShouldBeNil)
		So(recordCondition(db, e, time.Now(), true), ShouldNotBeNil)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		_, err = db.Exec(`DROP TRIGGER fail_condition`)
		So(err, ShouldBeNil)
		So(recordCondition(db, e, time.Now(), true), ShouldBeNil)
		_, err = manageEvent(db, e.ID, "pause", nil, time.Now())
		So(err, ShouldBeNil)
		_, err = manageEvent(db, e.ID, "resume", nil, time.Now())
		So(err, ShouldBeNil)
		So(recordCondition(db, e, time.Now(), false), ShouldBeNil)
		var value bool
		var seq int
		So(db.QueryRow(`SELECT condition_value,condition_sequence FROM events WHERE id=?`, e.ID).Scan(&value, &seq), ShouldBeNil)
		So(value, ShouldBeTrue)
		So(seq, ShouldEqual, 3)
	})
	Convey("Scripts accept data once, reject overrides, and distinguish no output from an error", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := Config{Mode: "repeat", WorkDir: t.TempDir(), Trigger: Schedule{Type: "script"}}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		check := func(output string) {
			e.Config.Trigger.commandConfig = commandConfig{"/usr/bin/printf", []string{"%s", output}, 1}
			So(observeCommand(context.Background(), db, e), ShouldBeNil)
		}
		check("")
		check(`{"source_id":"data","args":["override"]}`)
		check(`{"source_id":"trailing"} {}`)
		check(`{"source_id":"data","context":{"label":"fixture"}}`)
		check(`{"source_id":"data"}`)
		e.Config.Trigger.commandConfig = commandConfig{"/bin/sh", []string{"-c", "exit 1"}, 1}
		So(observeCommand(context.Background(), db, e), ShouldBeNil)
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		detail, err := getExecution(db, items[0].ID)
		So(err, ShouldBeNil)
		So(string(detail.Context.Data), ShouldEqual, `{"label":"fixture"}`)
		var errors int
		So(db.QueryRow(`SELECT count(*) FROM trigger_errors WHERE event_id=?`, e.ID).Scan(&errors), ShouldBeNil)
		So(errors, ShouldEqual, 3)
	})
}

func TestScanFiles(t *testing.T) {
	Convey("An instructions edit during stabilization keeps the file pending even after a stale registration", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := defaultConfig()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "old", "repeat", "trae", dir
		cfg.Trigger = Schedule{Type: "file", Directory: dir, Glob: "*.txt"}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(event event, offset time.Duration) {
			So(w.scanFiles(context.Background(), db, event, base.Add(offset)), ShouldBeNil)
		}
		scan(e, 0)
		So(os.WriteFile(filepath.Join(dir, "ready.txt"), []byte("fixture"), 0600), ShouldBeNil)
		scan(e, time.Second)
		updated, err := manageEvent(db, e.ID, "update", []byte(`{"instructions":"new"}`), base.Add(2*time.Second))
		So(err, ShouldBeNil)
		So(updated.Revision, ShouldEqual, e.Revision+1)
		scan(updated, 2999*time.Millisecond)
		scan(e, 3*time.Second) // Models an edit racing a scan's event snapshot.
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		scan(updated, 3250*time.Millisecond)
		scan(updated, 3500*time.Millisecond)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		detail, err := getExecution(db, items[0].ID)
		So(err, ShouldBeNil)
		So(detail.Snapshot.Instructions, ShouldEqual, "new")
	})
	Convey("A pause and resume between scans or a glob change rebaselines pending files", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := defaultConfig()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "fixture", "repeat", "trae", dir
		cfg.Trigger = Schedule{Type: "file", Directory: dir, Glob: "*.txt"}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(offset time.Duration) {
			So(w.scanFiles(context.Background(), db, e, base.Add(offset)), ShouldBeNil)
		}
		scan(0)
		path := filepath.Join(dir, "ready.txt")
		So(os.WriteFile(path, []byte("paused"), 0600), ShouldBeNil)
		scan(time.Second)
		_, err = manageEvent(db, e.ID, "pause", nil, base.Add(2*time.Second))
		So(err, ShouldBeNil)
		e, err = manageEvent(db, e.ID, "resume", nil, base.Add(2500*time.Millisecond))
		So(err, ShouldBeNil)
		scan(3 * time.Second)
		So(os.WriteFile(path, []byte("changed rule"), 0600), ShouldBeNil)
		scan(4 * time.Second)
		e, err = manageEvent(db, e.ID, "update", []byte(`{"trigger":{"glob":"ready.*"}}`), base.Add(5*time.Second))
		So(err, ShouldBeNil)
		scan(6 * time.Second)
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		So(os.WriteFile(path, []byte("fresh"), 0600), ShouldBeNil)
		scan(7 * time.Second)
		scan(9 * time.Second)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
	})
	Convey("Startup files and symlinks stay silent; changes must stabilize for two seconds", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := Config{Mode: "repeat", Trigger: Schedule{Type: "file", Directory: dir, Glob: "*.txt"}}
		e, err := createEvent(db, cfg)
		So(err, ShouldBeNil)
		old := filepath.Join(dir, "old.txt")
		So(os.WriteFile(old, []byte("baseline"), 0600), ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(offset time.Duration) {
			So(w.scanFiles(context.Background(), db, e, base.Add(offset)), ShouldBeNil)
		}
		scan(0)
		scan(3 * time.Second)
		So(os.Symlink(old, filepath.Join(dir, "link.txt")), ShouldBeNil)
		So(os.WriteFile(filepath.Join(dir, "ignored.log"), []byte("ignored"), 0600), ShouldBeNil)
		So(os.WriteFile(old, []byte("part"), 0600), ShouldBeNil)
		scan(4 * time.Second)
		So(os.WriteFile(old, []byte("complete"), 0600), ShouldBeNil)
		scan(5 * time.Second)
		scan(6999 * time.Millisecond)
		items, err := listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		scan(7 * time.Second)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		So(strings.HasPrefix(items[0].SourceID, "old.txt:"), ShouldBeTrue)
		detail, err := getExecution(db, items[0].ID)
		So(err, ShouldBeNil)
		So(bytes.Contains(detail.Context.Data, []byte(`"path":"old.txt"`)), ShouldBeTrue)
		So(os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new"), 0600), ShouldBeNil)
		scan(8 * time.Second)
		scan(10 * time.Second)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		w = &triggerWatch{}
		scan(12 * time.Second)
		scan(15 * time.Second)
		items, err = listExecutions(db, e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
	})
}
