package wake

import (
	"fmt"
	"testing"
	"time"

	. "github.com/smartystreets/goconvey/convey"
)

func TestCronCalendar(t *testing.T) {
	Convey("Impossible calendar dates fail, but Feb 29 survives non-leap centuries", t, func() {
		db := testStore(t)
		defer db.Close()
		cfg := Config{Mode: "repeat", Trigger: Schedule{Type: "schedule", Timezone: "UTC", Cron: "0 0 31 2 *"}}
		now := time.Date(2096, 3, 1, 0, 0, 0, 0, time.UTC)
		_, err := createEventAt(db, cfg, now)
		So(err, ShouldNotBeNil)
		cfg.Trigger.Cron = "0 0 29 2 *"
		e, err := createEventAt(db, cfg, now)
		So(err, ShouldBeNil)
		So(e.NextAt, ShouldNotBeNil)
		So(e.NextAt.Format(time.RFC3339), ShouldEqual, "2104-02-29T00:00:00Z")
	})
}

func TestM4ConfigRejections(t *testing.T) {
	Convey("Every trigger rejects non-contract fields and invalid values", t, func() {
		dir := t.TempDir()
		for _, trigger := range []string{
			`{"type":"schedule","cron":"*/5 * * * * *"}`,
			`{"type":"schedule","cron":"TZ=UTC 5 * * *"}`,
			`{"type":"schedule","cron":"* * * * *","timezone":"invalid"}`,
			`{"type":"webhook","token":"fixture token"}`,
			`{"type":"webhook","token":"fixture-token","command":"/usr/bin/true"}`,
			fmt.Sprintf(`{"type":"file","directory":%q,"glob":"../*.txt"}`, dir),
			`{"type":"condition","command":"true"}`,
			`{"type":"condition","command":"/usr/bin/true","args":[null]}`,
			`{"type":"script","command":"/usr/bin/true","timeout_seconds":0}`,
			`{"type":"script","command":"/usr/bin/true","interval_seconds":null}`,
		} {
			raw := fmt.Sprintf(`{"name":"fixture","mode":"repeat","agent":"trae","instructions":"Fixture","work_dir":%q,"trigger":%s}`, dir, trigger)
			_, err := parseConfig([]byte(raw))
			So(err, ShouldNotBeNil)
		}
	})
}
