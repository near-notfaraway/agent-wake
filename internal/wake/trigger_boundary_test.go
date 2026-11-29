package wake

import (
	"go/parser"
	"go/token"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestTriggerBoundary(t *testing.T) {
	Convey("Service owns the lifecycle and delegates local observation to trigger", t, func() {
		file, err := parser.ParseFile(token.NewFileSet(), "service.go", nil, parser.ImportsOnly)
		So(err, ShouldBeNil)
		var delegates bool
		for _, spec := range file.Imports {
			delegates = delegates || spec.Path.Value == `"agent-wake/internal/wake/trigger"`
		}
		So(delegates, ShouldBeTrue)
	})
}
