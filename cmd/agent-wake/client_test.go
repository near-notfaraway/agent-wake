package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"agent-wake/internal/wake"
	. "github.com/smartystreets/goconvey/convey"
)

func TestCall(t *testing.T) {
	Convey("The Unix client validates permissions and accepts only a single successful envelope", t, func() {
		dir, err := os.MkdirTemp("/tmp", "wake-client-ut-")
		So(err, ShouldBeNil)
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "control.sock")
		_, err = call(dir, path, "GET", "/events", nil, nil)
		So(err, ShouldNotBeNil)
		So(err.(*wake.Problem).Code, ShouldEqual, "service_unavailable")
		listener, err := net.Listen("unix", path)
		So(err, ShouldBeNil)
		So(os.Chmod(path, 0600), ShouldBeNil)
		requests := make(chan *http.Request, 1)
		bodies := make(chan string, 1)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/forward":
				body, err := io.ReadAll(r.Body)
				if err != nil {
					w.WriteHeader(500)
					return
				}
				requests <- r
				bodies <- string(body)
				io.WriteString(w, `{"data":{"ok":true}}`)
			case "/problem":
				w.WriteHeader(409)
				io.WriteString(w, `{"error":{"code":"conflict","message":"fixture conflict"}}`)
			case "/trailing":
				io.WriteString(w, `{"data":{}} {}`)
			case "/malformed":
				io.WriteString(w, `broken`)
			case "/nodata":
				io.WriteString(w, `{}`)
			case "/wrongstatus":
				w.WriteHeader(202)
				io.WriteString(w, `{"data":{}}`)
			}
		})}
		done := make(chan error, 1)
		go func() { done <- server.Serve(listener) }()
		defer func() {
			_ = server.Close()
			<-done
		}()
		out, err := call(dir, path, "POST", "/forward", url.Values{"id": {"a & b"}}, []byte("literal input"))
		So(err, ShouldBeNil)
		So(string(out.(json.RawMessage)), ShouldEqual, `{"ok":true}`)
		req := <-requests
		So(req.Method, ShouldEqual, "POST")
		So(req.URL.Query().Get("id"), ShouldEqual, "a & b")
		So(<-bodies, ShouldEqual, "literal input")
		_, err = call(dir, path, "POST", "/problem", nil, nil)
		So(err, ShouldResemble, &wake.Problem{Code: "conflict", Message: "fixture conflict"})
		for _, route := range []string{"/trailing", "/malformed", "/nodata", "/wrongstatus"} {
			_, err := call(dir, path, "GET", route, nil, nil)
			So(err, ShouldNotBeNil)
			So(err.(*wake.Problem).Code, ShouldEqual, "service_unavailable")
		}
		_, err = call(dir, path, "bad method", "/", nil, nil)
		So(err, ShouldNotBeNil)
		So(server.Close(), ShouldBeNil)
		_, err = call(dir, path, "GET", "/events", nil, nil)
		So(err, ShouldNotBeNil)
	})
}
