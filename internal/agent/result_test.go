package agent

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestWriteSchema(t *testing.T) {
	PatchConvey("The schema is private and its failure paths remove temporary files", t, func() {
		Convey("success", func() {
			path, failure := writeSchema("test")
			So(path, ShouldNotBeEmpty)
			defer os.Remove(path)
			So(failure, ShouldResemble, Outcome{})
			info, err := os.Stat(path)
			So(err, ShouldBeNil)
			So(info.Mode().Perm(), ShouldEqual, 0600)
			raw, err := os.ReadFile(path)
			So(err, ShouldBeNil)
			So(string(raw), ShouldEqual, resultSchema)
		})
		PatchConvey("creation denied", func() {
			Mock(os.CreateTemp).Return(nil, os.ErrPermission).Build()
			path, failure := writeSchema("test")
			So(path, ShouldBeEmpty)
			So(failure, ShouldResemble, outcome(NeedsUser, "schema_create_failed"))
		})
		PatchConvey("write failure cleans up", func() {
			f, err := os.CreateTemp(t.TempDir(), "schema")
			So(err, ShouldBeNil)
			So(f.Close(), ShouldBeNil)
			Mock(os.CreateTemp).Return(f, nil).Build()
			path, failure := writeSchema("test")
			So(path, ShouldBeEmpty)
			So(failure, ShouldResemble, outcome(Failed, "schema_write_failed"))
			_, err = os.Stat(f.Name())
			So(errors.Is(err, os.ErrNotExist), ShouldBeTrue)
		})
	})
}

func TestOutcome(t *testing.T) {
	Convey("Adapter failures contain no task payload", t, func() {
		So(outcome(Failed, "reason"), ShouldResemble, Outcome{Status: Failed, Reason: "reason"})
	})
}

func TestInterruption(t *testing.T) {
	Convey("Context termination maps to an explicit adapter status", t, func() {
		out, stopped := interruption(context.Background())
		So(stopped, ShouldBeFalse)
		So(out, ShouldResemble, Outcome{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		out, stopped = interruption(ctx)
		So(stopped, ShouldBeTrue)
		So(out, ShouldResemble, outcome(Canceled, "canceled"))
		ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		out, stopped = interruption(ctx)
		So(stopped, ShouldBeTrue)
		So(out, ShouldResemble, outcome(Failed, "deadline_exceeded"))
	})
}

func TestScanEvents(t *testing.T) {
	Convey("Blank lines are ignored and visitor rejection stops scanning", t, func() {
		var lines []string
		So(scanEvents([]byte(" \n first \r\n\nsecond"), func(line []byte) bool {
			lines = append(lines, string(line))
			return true
		}), ShouldBeTrue)
		So(lines, ShouldResemble, []string{"first", "second"})
		visits := 0
		So(scanEvents([]byte("a\nb"), func([]byte) bool { visits++; return false }), ShouldBeFalse)
		So(visits, ShouldEqual, 1)
		So(scanEvents(nil, func([]byte) bool { t.Fatal("empty stream visited"); return true }), ShouldBeTrue)
	})
}

func TestReadEvents(t *testing.T) {
	Convey("Native diagnostics are retained and terminal ordering is checked", t, func() {
		events, valid := readEvents([]byte(`{"type":"error","message":"first"}` + "\n" +
			`{"type":"item.completed","item":{"type":"agent_message","text":"progress"}}` + "\n" +
			`{"type":"item.completed","item":{"type":"agent_message","text":"result"}}` + "\n" +
			`{"type":"turn.failed","error":{"message":"failed"}}`))
		So(valid, ShouldBeTrue)
		So(events, ShouldResemble, turnEvents{terminal: "turn.failed", message: "result", sawError: true, errors: []string{"first", "failed"}})
		for _, data := range []string{"broken", `{}`, done + "\n" + done, done + "\n" + okMessage} {
			_, valid := readEvents([]byte(data))
			So(valid, ShouldBeFalse)
		}
	})
}

func TestReadResult(t *testing.T) {
	Convey("Only a complete schema-conforming task result is accepted", t, func() {
		So(readResult(`{"status":"completed","summary":" x ","artifacts":["a",""]}`, "invalid"),
			ShouldResemble, Outcome{Status: Completed, Summary: " x ", Artifacts: []string{"a", ""}})
		for _, data := range []string{
			`Please review Personal OS this week.`, `null`, `{}`, `{"status":"canceled","summary":"x","artifacts":[]}`,
			`{"status":"completed","summary":" ","artifacts":[]}`,
			`{"status":"completed","summary":"x","artifacts":null}`,
			`{"status":"completed","summary":"x","artifacts":[null]}`,
			`{"status":"completed","summary":"x","artifacts":[],"extra":1}`,
			`{"status":"completed","summary":"x","artifacts":[]} {}`,
		} {
			So(readResult(data, "invalid"), ShouldResemble, outcome(Failed, "invalid"))
		}
	})
}
