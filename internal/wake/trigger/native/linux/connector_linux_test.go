package main

import (
	"encoding/binary"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestDecodeEvent(t *testing.T) {
	Convey("A Linux process connector message carries the exec instance and thread group", t, func() {
		raw := make([]byte, 60)
		order := binary.NativeEndian
		order.PutUint32(raw[0:], uint32(len(raw)))
		order.PutUint16(raw[4:], 3)
		order.PutUint32(raw[16:], 1)
		order.PutUint32(raw[20:], 1)
		order.PutUint16(raw[32:], 24)
		order.PutUint32(raw[36:], 2)
		order.PutUint64(raw[44:], 98765)
		order.PutUint32(raw[52:], 42)
		order.PutUint32(raw[56:], 40)
		event, err := decodeEvent(raw)
		So(err, ShouldBeNil)
		So(event.kind, ShouldEqual, 2)
		So(event.pid, ShouldEqual, 42)
		So(event.tgid, ShouldEqual, 40)
		So(event.stamp, ShouldEqual, 98765)
		_, err = decodeEvent(raw[:55])
		So(err, ShouldNotBeNil)
	})
}
