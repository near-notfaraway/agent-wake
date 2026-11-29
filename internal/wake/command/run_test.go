package command

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"agent-wake/internal/wake/config"
	. "github.com/smartystreets/goconvey/convey"
)

func TestRun(t *testing.T) {
	Convey("A configured command runs in the task directory with its supplied input and arguments", t, func() {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		So(err, ShouldBeNil)
		cfg := config.CommandConfig{Command: "/bin/sh", Args: []string{"-c", `pwd; printf '%s\n' "$1"; cat`, "fixture", "literal $value"}, TimeoutSeconds: 3}
		var output bytes.Buffer
		So(Run(context.Background(), cfg, dir, strings.NewReader("input"), &output), ShouldBeNil)
		So(output.String(), ShouldEqual, dir+"\nliteral $value\ninput")
	})
}
