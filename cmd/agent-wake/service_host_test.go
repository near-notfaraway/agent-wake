package main

import (
	"os"
	"path/filepath"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestPublishManifest(t *testing.T) {
	Convey("A service manifest is published without overwriting", t, func() {
		path := filepath.Join(t.TempDir(), "fixture")
		raw := []byte("service configuration")
		So(publishManifest(path, raw), ShouldBeNil)
		So(publishManifest(path, []byte("overwrite")), ShouldNotBeNil)
	})
}

func TestReadManifest(t *testing.T) {
	Convey("A service manifest is read only when private", t, func() {
		path := filepath.Join(t.TempDir(), "fixture")
		raw := []byte("service configuration")
		So(publishManifest(path, raw), ShouldBeNil)
		got, err := readManifest(path)
		So(err, ShouldBeNil)
		So(string(got), ShouldEqual, string(raw))
		So(os.Chmod(path, 0644), ShouldBeNil)
		_, err = readManifest(path)
		So(err, ShouldNotBeNil)
	})
}
