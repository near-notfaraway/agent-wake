package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// request replaces the set of watched executables for the next subscription revision.
type request struct {
	Version     int              // Wire protocol version.
	Request     uint64           // Monotonic request identifier.
	Executables map[string]uint8 // Paths and their launch/exit masks.
}

type message map[string]any

// output serializes native observations and status changes onto the private pipe.
type output struct {
	seq uint64        // Last emitted sequence number.
	enc *json.Encoder // Encoder owned by the main loop.
}

func (o *output) emit(kind string, msg message) error {
	o.seq++
	msg["version"], msg["sequence"], msg["kind"] = 1, o.seq, kind
	return o.enc.Encode(msg)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	out := output{enc: json.NewEncoder(os.Stdout)}
	if err := run(ctx, &out); err != nil {
		if out.emit("fault", message{"reason": err.Error()}) != nil {
			fmt.Fprintln(os.Stderr, "system listener:", err)
		}
		os.Exit(1)
	}
}

// run opens one kernel subscription and multiplexes rule commits with native events.
func run(ctx context.Context, out *output) error {
	if err := checkPrivileges(); err != nil {
		return err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return fmt.Errorf("read Linux boot identity: %w", err)
	}
	conn, err := openConnector()
	if err != nil {
		return err
	}
	fd := int(conn.Fd())
	defer conn.Close()
	defer sendControl(fd, 2, 0)
	l := lifecycle{uid: uint32(os.Getuid()), boot: strings.TrimSpace(string(boot)), tracked: make(map[int]processIdentity)}
	requests, events, failed := make(chan request), make(chan processEvent, 128), make(chan error, 1)
	go readRequests(ctx, requests, failed)
	go readEvents(ctx, fd, events, failed)
	var last uint64
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case req, ok := <-requests:
			if !ok {
				return nil
			}
			if req.Version != 1 || req.Request <= last || !validPaths(req.Executables) {
				return errors.New("invalid Linux listener subscription")
			}
			last = req.Request
			if err := l.apply(req.Executables); err != nil {
				return err
			}
			if err := out.emit("ready", message{"request": last}); err != nil {
				return err
			}
		case ev := <-events:
			if err := l.observe(ev, out); err != nil {
				return err
			}
		}
	}
}

func checkPrivileges() error {
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return errors.New("Linux listener must run as the unprivileged service user")
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&header, &caps[0]); err != nil {
		return fmt.Errorf("check Linux listener capabilities: %w", err)
	}
	if caps[0].Permitted&^(1<<unix.CAP_NET_ADMIN) != 0 || caps[1].Permitted != 0 {
		return errors.New("Linux listener must have at most CAP_NET_ADMIN")
	}
	return nil
}

func validPaths(paths map[string]uint8) bool {
	for path, mask := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) >= 4096 ||
			strings.ContainsRune(path, 0) || mask == 0 || mask&^(matchLaunch|matchTerminate) != 0 {
			return false
		}
	}
	return len(paths) != 0
}

// readRequests decodes bounded newline-delimited messages until the service closes stdin.
func readRequests(ctx context.Context, dst chan<- request, failed chan<- error) {
	scan := bufio.NewScanner(os.Stdin)
	scan.Buffer(make([]byte, 4096), 256<<10)
	for scan.Scan() {
		var req request
		if json.Unmarshal(scan.Bytes(), &req) != nil {
			sendFailure(ctx, failed, errors.New("invalid Linux listener request"))
			return
		}
		select {
		case dst <- req:
		case <-ctx.Done():
			return
		}
	}
	if err := scan.Err(); err != nil {
		sendFailure(ctx, failed, fmt.Errorf("read Linux listener request: %w", err))
		return
	}
	close(dst)
}

// readEvents blocks in netlink until the kernel delivers data; socket overruns stop the source.
func readEvents(ctx context.Context, fd int, events chan<- processEvent, failed chan<- error) {
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	sequence := make(map[uint32]uint32)
	for ctx.Err() == nil {
		if _, err := unix.Poll(poll, -1); err != nil {
			if err == unix.EINTR {
				continue
			}
			sendFailure(ctx, failed, fmt.Errorf("wait for process connector: %w", err))
			return
		}
		ev, err := receiveEvent(fd)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil {
			sendFailure(ctx, failed, fmt.Errorf("read process connector: %w", err))
			return
		}
		if ev.stamp != 0 {
			if previous, ok := sequence[ev.cpu]; ok && ev.seq != previous+1 {
				sendFailure(ctx, failed, fmt.Errorf("process connector sequence gap on CPU %d", ev.cpu))
				return
			}
			sequence[ev.cpu] = ev.seq
		}
		if ev.kind != procExec && ev.kind != procExit {
			continue
		}
		select {
		case events <- ev:
		case <-ctx.Done():
			return
		}
	}
}

func sendFailure(ctx context.Context, failed chan<- error, err error) {
	select {
	case failed <- err:
	case <-ctx.Done():
	}
}
