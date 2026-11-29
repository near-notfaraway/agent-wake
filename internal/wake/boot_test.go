package wake

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"testing"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestBootID(t *testing.T) {
	PatchConvey("Platform boot identity is trimmed and unavailable identity proves nothing", t, func() {
		Mock((*exec.Cmd).Output).Return([]byte(" fixture-id \n"), nil).Build()
		Mock(os.ReadFile).To(func(path string) ([]byte, error) {
			So(path, ShouldEqual, "/proc/sys/kernel/random/boot_id")
			return []byte(" fixture-id \n"), nil
		}).Build()
		want := "fixture-id"
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			want = ""
		}
		So(bootID(), ShouldEqual, want)
		PatchConvey("query failure", func() {
			Mock((*exec.Cmd).Output).Return(nil, errors.New("sysctl fixture")).Build()
			Mock(os.ReadFile).Return(nil, errors.New("proc fixture")).Build()
			So(bootID(), ShouldBeEmpty)
		})
		PatchConvey("empty identity", func() {
			Mock((*exec.Cmd).Output).Return([]byte(" \n"), nil).Build()
			Mock(os.ReadFile).Return([]byte(" \n"), nil).Build()
			So(bootID(), ShouldBeEmpty)
		})
	})
	Convey("The native identity stays stable during this boot", t, func() {
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			So(bootID(), ShouldBeEmpty)
			return
		}
		id := bootID()
		So(id, ShouldNotBeEmpty)
		So(bootID(), ShouldEqual, id)
	})
}
