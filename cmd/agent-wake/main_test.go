package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestMain(t *testing.T) {
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append(os.Args[:1], os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}

	PatchConvey("The entrypoint renders plain help or JSON as requested", t, func() {
		for _, tc := range []struct {
			args []string
			out  any
			want string
		}{
			{[]string{"help"}, helpOutput{Usage: "Usage: fixture\n"}, "Usage: fixture\n"},
			{[]string{"--json", "help"}, helpOutput{Usage: "Usage: fixture\n"}, `{"data":{"usage":"Usage: fixture\n"}}` + "\n"},
			{[]string{"--json"}, nil, `{"data":{}}` + "\n"},
			{nil, nil, ""},
		} {
			PatchConvey(fmt.Sprintf("%v / %v", tc.args, tc.out), func() {
				Mock(run).Return(tc.out, nil).Build()
				read, write, err := os.Pipe()
				So(err, ShouldBeNil)
				defer read.Close()
				oldArgs, oldOut := os.Args, os.Stdout
				os.Args = append([]string{"agent-wake"}, tc.args...)
				os.Stdout = write
				defer func() { os.Args, os.Stdout = oldArgs, oldOut; _ = write.Close() }()
				main()
				So(write.Close(), ShouldBeNil)
				raw, err := io.ReadAll(read)
				So(err, ShouldBeNil)
				So(string(raw), ShouldEqual, tc.want)
			})
		}
		PatchConvey("Version lookup works without a configured or running service", func() {
			bin, err := os.Executable()
			So(err, ShouldBeNil)
			for _, tc := range []struct {
				args []string
				want string
			}{
				{[]string{"--version"}, "1.0.1\n"},
				{[]string{"--data-dir", "relative", "--version"}, "1.0.1\n"},
				{[]string{"--version", "--json"}, `{"data":{"version":"1.0.1"}}` + "\n"},
			} {
				out, err := exec.Command(bin, append([]string{"-test.run=^TestMain$", "--"}, tc.args...)...).CombinedOutput()
				So(err, ShouldBeNil)
				So(string(out), ShouldEqual, tc.want)
			}
		})
	})
}
