package trigger

import (
	"agent-wake/internal/wake/store"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestTriggerWatchScanFiles(t *testing.T) {
	Convey("An instructions edit during stabilization keeps the file pending even after a stale registration", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := config.Default()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "old", "repeat", "trae", dir
		cfg.Trigger = config.TriggerConfig{Type: "file", Directory: dir, Glob: "*.txt"}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(event store.Event, offset time.Duration) {
			So(w.scanFiles(context.Background(), db.Store, event, base.Add(offset), discardReport), ShouldBeNil)
		}
		scan(e, 0)
		So(os.WriteFile(filepath.Join(dir, "ready.txt"), []byte("fixture"), 0600), ShouldBeNil)
		scan(e, time.Second)
		updated, err := db.ManageEvent(e.ID, "update", []byte(`{"instructions":"new"}`), base.Add(2*time.Second), nil)
		So(err, ShouldBeNil)
		So(updated.Revision, ShouldEqual, e.Revision+1)
		scan(updated, 2999*time.Millisecond)
		scan(e, 3*time.Second) // Models an edit racing a scan's event snapshot.
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		scan(updated, 3250*time.Millisecond)
		scan(updated, 3500*time.Millisecond)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		detail, err := db.GetExecution(context.Background(), items[0].ID)
		So(err, ShouldBeNil)
		So(detail.Snapshot.Instructions, ShouldEqual, "new")
	})
	Convey("A pause and resume between scans or a glob change rebaselines pending files", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := config.Default()
		cfg.Name, cfg.Instructions, cfg.Mode, cfg.Agent, cfg.WorkDir = "fixture", "fixture", "repeat", "trae", dir
		cfg.Trigger = config.TriggerConfig{Type: "file", Directory: dir, Glob: "*.txt"}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(offset time.Duration) {
			So(w.scanFiles(context.Background(), db.Store, e, base.Add(offset), discardReport), ShouldBeNil)
		}
		scan(0)
		path := filepath.Join(dir, "ready.txt")
		So(os.WriteFile(path, []byte("paused"), 0600), ShouldBeNil)
		scan(time.Second)
		_, err = db.ManageEvent(e.ID, "pause", nil, base.Add(2*time.Second), nil)
		So(err, ShouldBeNil)
		e, err = db.ManageEvent(e.ID, "resume", nil, base.Add(2500*time.Millisecond), nil)
		So(err, ShouldBeNil)
		scan(3 * time.Second)
		So(os.WriteFile(path, []byte("changed rule"), 0600), ShouldBeNil)
		scan(4 * time.Second)
		e, err = db.ManageEvent(e.ID, "update", []byte(`{"trigger":{"glob":"ready.*"}}`), base.Add(5*time.Second), nil)
		So(err, ShouldBeNil)
		scan(6 * time.Second)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		So(os.WriteFile(path, []byte("fresh"), 0600), ShouldBeNil)
		scan(7 * time.Second)
		scan(9 * time.Second)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
	})
	Convey("Startup files and symlinks stay silent; changes must stabilize for two seconds", t, func() {
		db := testStore(t)
		defer db.Close()
		dir := t.TempDir()
		cfg := config.Config{Mode: "repeat", Trigger: config.TriggerConfig{Type: "file", Directory: dir, Glob: "*.txt"}}
		e, err := createTestEvent(db, cfg)
		So(err, ShouldBeNil)
		old := filepath.Join(dir, "old.txt")
		So(os.WriteFile(old, []byte("baseline"), 0600), ShouldBeNil)
		w := &triggerWatch{}
		base := time.Now()
		scan := func(offset time.Duration) {
			So(w.scanFiles(context.Background(), db.Store, e, base.Add(offset), discardReport), ShouldBeNil)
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
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)
		scan(7 * time.Second)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 1)
		So(strings.HasPrefix(items[0].SourceID, "old.txt:"), ShouldBeTrue)
		detail, err := db.GetExecution(context.Background(), items[0].ID)
		So(err, ShouldBeNil)
		So(bytes.Contains(detail.Context.Data, []byte(`"path":"old.txt"`)), ShouldBeTrue)
		So(os.WriteFile(filepath.Join(dir, "new.txt"), []byte("new"), 0600), ShouldBeNil)
		scan(8 * time.Second)
		scan(10 * time.Second)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
		w = &triggerWatch{}
		scan(12 * time.Second)
		scan(15 * time.Second)
		items, err = db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldHaveLength, 2)
	})
}

func TestFileDigest(t *testing.T) {
	Convey("Digests accept a stable regular file and reject replacements, symlinks and cancellation", t, func() {
		dir := t.TempDir()
		path := filepath.Join(dir, "file")
		So(os.WriteFile(path, []byte("contents"), 0600), ShouldBeNil)
		info, err := os.Lstat(path)
		So(err, ShouldBeNil)
		digest, err := fileDigest(context.Background(), path, info)
		So(err, ShouldBeNil)
		hash := sha256.Sum256([]byte("contents"))
		So(digest, ShouldEqual, hex.EncodeToString(hash[:]))
		Convey("cancellation", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			digest, err := fileDigest(ctx, path, info)
			So(errors.Is(err, context.Canceled), ShouldBeTrue)
			So(digest, ShouldBeEmpty)
		})
		Convey("changed file version", func() {
			So(os.WriteFile(path, []byte("different length"), 0600), ShouldBeNil)
			digest, err := fileDigest(context.Background(), path, info)
			So(err, ShouldBeNil)
			So(digest, ShouldBeEmpty)
		})
		Convey("symlink and missing path", func() {
			link := filepath.Join(dir, "link")
			So(os.Symlink(path, link), ShouldBeNil)
			_, err := fileDigest(context.Background(), link, info)
			So(err, ShouldNotBeNil)
			_, err = fileDigest(context.Background(), path+"/missing", info)
			So(err, ShouldNotBeNil)
		})
	})
}

func TestCancelReaderRead(t *testing.T) {
	Convey("Cancellation prevents reads from reaching the source", t, func() {
		ctx, cancel := context.WithCancel(context.Background())
		source := strings.NewReader("data")
		reader := cancelReader{ctx, source}
		buf := make([]byte, 2)
		n, err := reader.Read(buf)
		So(err, ShouldBeNil)
		So(n, ShouldEqual, 2)
		So(string(buf), ShouldEqual, "da")
		cancel()
		n, err = reader.Read(buf)
		So(n, ShouldBeZeroValue)
		So(errors.Is(err, context.Canceled), ShouldBeTrue)
		So(source.Len(), ShouldEqual, 2)
	})
}
