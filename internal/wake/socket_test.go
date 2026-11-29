package wake

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func shortDataDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wake-ut-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestSocketPath(t *testing.T) {
	Convey("Socket addresses are absolute and fit the Darwin address limit", t, func() {
		path, err := SocketPath("/tmp/work")
		So(err, ShouldBeNil)
		So(path, ShouldEqual, "/tmp/work/control.sock")
		_, err = SocketPath("relative")
		So(err, ShouldNotBeNil)
		dir := "/" + strings.Repeat("a", 89)
		path, err = SocketPath(dir)
		So(err, ShouldBeNil)
		So(len(path), ShouldEqual, 103)
		_, err = SocketPath(dir + "a")
		So(err, ShouldNotBeNil)
	})
}

func TestPrivateFile(t *testing.T) {
	Convey("Private files reject symlinks, public files and directories", t, func() {
		dir := shortDataDir(t)
		path := filepath.Join(dir, "private")
		f, err := privateFile(path)
		So(err, ShouldBeNil)
		So(f.Close(), ShouldBeNil)
		So(checkPrivate(path, 0600), ShouldBeNil)
		Convey("a symlink cannot redirect writes", func() {
			link := filepath.Join(dir, "link")
			So(os.Symlink(path, link), ShouldBeNil)
			_, err = privateFile(link)
			So(err, ShouldNotBeNil)
			So(checkPrivate(link, 0600), ShouldNotBeNil)
		})
		Convey("public permissions are rejected", func() {
			So(os.Chmod(path, 0644), ShouldBeNil)
			_, err = privateFile(path)
			So(err, ShouldNotBeNil)
		})
		Convey("a directory cannot be used as a file", func() {
			_, err = privateFile(dir)
			So(err, ShouldNotBeNil)
		})
	})
}

func TestPrivateMode(t *testing.T) {
	Convey("Mode checks include type and owner", t, func() {
		dir := shortDataDir(t)
		info, err := os.Lstat(dir)
		So(err, ShouldBeNil)
		So(privateMode(info, os.ModeDir|0700), ShouldBeTrue)
		So(privateMode(info, 0600), ShouldBeFalse)
		So(checkPrivate(dir+"/missing", 0600), ShouldNotBeNil)
	})
}

func TestAcquireLock(t *testing.T) {
	Convey("Service and launch locks are independent and exclusive", t, func() {
		dir := filepath.Join(shortDataDir(t), "data")
		service, err := acquireLock(dir)
		So(err, ShouldBeNil)
		defer service.Close()
		_, err = acquireLock(dir)
		So(errors.Is(err, errConflict), ShouldBeTrue)
		launch, err := LockLaunch(dir, false)
		So(err, ShouldBeNil)
		defer launch.Close()
		_, err = LockLaunch(dir, false)
		So(err, ShouldNotBeNil)
		So(err.(*Problem).Code, ShouldEqual, "conflict")
		So(launch.Close(), ShouldBeNil)
		again, err := LockLaunch(dir, false)
		So(err, ShouldBeNil)
		So(again.Close(), ShouldBeNil)
		_, err = LockLaunch(dir+"/missing", false)
		So(errors.Is(err, os.ErrNotExist), ShouldBeTrue)
	})
}

func TestLockDataDir(t *testing.T) {
	Convey("Lock directories must already be private or be created privately", t, func() {
		dir := shortDataDir(t)
		So(os.Chmod(dir, 0755), ShouldBeNil)
		_, err := lockDataDir(dir, "lock", false)
		So(err, ShouldNotBeNil)
		_, err = lockDataDir(filepath.Join(dir, "missing", "nested"), "lock", true)
		So(err, ShouldNotBeNil)
	})
}

func TestListen(t *testing.T) {
	Convey("The listener rejects active sockets and replaces only stale private sockets", t, func() {
		dir := shortDataDir(t)
		path, err := SocketPath(dir)
		So(err, ShouldBeNil)
		listener, err := listen(path)
		So(err, ShouldBeNil)
		So(CheckSocket(dir, path), ShouldBeNil)
		_, err = listen(path)
		So(errors.Is(err, errConflict), ShouldBeTrue)
		listener.SetUnlinkOnClose(false)
		So(listener.Close(), ShouldBeNil)
		listener, err = listen(path)
		So(err, ShouldBeNil)
		So(listener.Close(), ShouldBeNil)
		So(os.WriteFile(path, nil, 0600), ShouldBeNil)
		_, err = listen(path)
		So(err, ShouldNotBeNil)
		_, err = net.Dial("unix", path)
		So(err, ShouldNotBeNil)
		So(os.Chmod(dir, 0755), ShouldBeNil)
		So(CheckSocket(dir, path), ShouldNotBeNil)
	})
}
