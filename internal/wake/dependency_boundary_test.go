package wake

import (
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"

	. "github.com/smartystreets/goconvey/convey"
)

func TestStorageBoundary(t *testing.T) {
	Convey("Wake orchestration does not import SQL or the SQLite driver", t, func() {
		packages, err := parser.ParseDir(token.NewFileSet(), ".", func(info fs.FileInfo) bool {
			name := info.Name()
			return !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") && !strings.HasSuffix(name, "_test.go")
		}, parser.ImportsOnly)
		So(err, ShouldBeNil)
		for name, file := range packages["wake"].Files {
			for _, spec := range file.Imports {
				path := spec.Path.Value
				if path == `"database/sql"` || path == `"github.com/mattn/go-sqlite3"` {
					t.Errorf("%s imports %s; SQLite belongs in wake/store", name, path)
				}
			}
		}
	})
}

func TestScheduleBoundary(t *testing.T) {
	Convey("Configuration uses the shared calendar instead of the cron engine directly", t, func() {
		packages, err := parser.ParseDir(token.NewFileSet(), "config", func(info fs.FileInfo) bool {
			name := info.Name()
			return !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") && !strings.HasSuffix(name, "_test.go")
		}, parser.ImportsOnly)
		So(err, ShouldBeNil)
		for name, file := range packages["config"].Files {
			for _, spec := range file.Imports {
				if spec.Path.Value == `"github.com/robfig/cron/v3"` {
					t.Errorf("%s imports the cron engine directly; use the shared schedule package", name)
				}
			}
		}
	})
}

func TestStoreAgentBoundary(t *testing.T) {
	Convey("Store does not import the Agent adapters", t, func() {
		packages, err := parser.ParseDir(token.NewFileSet(), "store", func(info fs.FileInfo) bool {
			return !strings.HasSuffix(info.Name(), "_test.go")
		}, parser.ImportsOnly)
		So(err, ShouldBeNil)
		for name, file := range packages["store"].Files {
			for _, spec := range file.Imports {
				if spec.Path.Value == `"agent-wake/internal/agent"` {
					t.Errorf("%s imports Agent adapters; the scheduler translates runner outcomes", name)
				}
			}
		}
	})
}
