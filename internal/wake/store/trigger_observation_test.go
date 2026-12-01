package store

import (
	"context"
	"testing"
	"time"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestStoreRecordCondition(t *testing.T) {
	Convey("A condition edge and its baseline commit together", t, func() {
		db := testStore(t)
		defer db.Close()
		now := time.Now()
		e, err := db.CreateEvent(config.Config{Mode: "repeat", Trigger: config.TriggerConfig{Type: "condition"}}, now)
		So(err, ShouldBeNil)
		So(db.RecordCondition(e, now, false), ShouldBeNil)
		_, err = db.db.Exec(`CREATE TRIGGER fail_condition BEFORE UPDATE OF condition_value ON events
			WHEN NEW.condition_value=1 BEGIN SELECT RAISE(ABORT,'condition rollback'); END`)
		So(err, ShouldBeNil)
		So(db.RecordCondition(e, now, true), ShouldNotBeNil)
		items, err := db.ListExecutions(context.Background(), e.ID)
		So(err, ShouldBeNil)
		So(items, ShouldBeEmpty)

		_, err = db.db.Exec(`DROP TRIGGER fail_condition`)
		So(err, ShouldBeNil)
		So(db.RecordCondition(e, now, true), ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "pause", nil, now, nil)
		So(err, ShouldBeNil)
		_, err = db.ManageEvent(e.ID, "resume", nil, now, nil)
		So(err, ShouldBeNil)
		So(db.RecordCondition(e, now, false), ShouldBeNil)
		var value bool
		var seq int
		So(db.db.QueryRow(`SELECT condition_value,condition_sequence FROM events WHERE id=?`, e.ID).Scan(&value, &seq), ShouldBeNil)
		So(value, ShouldBeTrue)
		So(seq, ShouldEqual, 1)
	})
}
