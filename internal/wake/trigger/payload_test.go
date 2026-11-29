package trigger

import (
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestParsePayload(t *testing.T) {
	Convey("Trigger payloads require a source ID and an optional object context", t, func() {
		id, data, err := ParsePayload([]byte(`{"source_id":"literal id","context":{"label":"ok"}}`))
		So(err, ShouldBeNil)
		So(id, ShouldEqual, "literal id")
		So(string(data), ShouldEqual, `{"label":"ok"}`)
		for _, raw := range []string{
			string([]byte{0xff}), strings.Repeat(" ", MaxPayloadBytes+1), `{"source_id":""}`,
			`{"source_id":" "}`, `{"source_id":"\u0000"}`, `{"source_id":"x","context":[]}`,
			`{"source_id":"x","context":true}`, `{"source_id":"x","context":null}`, `{"source_id":"x","source_id":"y"}`,
		} {
			_, _, err := ParsePayload([]byte(raw))
			So(err, ShouldNotBeNil)
		}
	})
}
