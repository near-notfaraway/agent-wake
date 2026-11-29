package wake

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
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

func notificationStates(db *storeFixture, id string) ([]store.NotificationState, error) {
	detail, err := db.GetExecution(context.Background(), id)
	return detail.Notifications, err
}

func conditionConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Name, cfg.Instructions, cfg.Agent, cfg.Mode, cfg.WorkDir = "fixture", "task", "trae", "repeat", t.TempDir()
	cfg.Trigger = config.TriggerConfig{Type: "condition", IntervalSeconds: 10,
		CommandConfig: config.CommandConfig{Command: "/bin/test", Args: []string{"-f", "ready"}, TimeoutSeconds: 1}}
	return cfg
}
