package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	matchLaunch = 1 << iota
	matchTerminate
)

// processIdentity captures the procfs lifetime and an observed exec within it.
type processIdentity struct {
	path  string // Exact procfs executable path.
	start string // Process start tick used to distinguish PID reuse.
	exec  uint64 // Kernel timestamp of the observed exec, or zero for a baseline.
}

func (p processIdentity) instance(boot string) string {
	return fmt.Sprintf("%s:%s:%d", boot, p.start, p.exec)
}

// readProcess resolves executable identity only for this service user's processes.
func readProcess(pid int, uid uint32) (processIdentity, bool) {
	var id processIdentity
	base := "/proc/" + strconv.Itoa(pid)
	var dir unix.Stat_t
	if unix.Stat(base, &dir) != nil || dir.Uid != uid {
		return id, false
	}
	start, _, err := processStat(base + "/stat")
	if err != nil {
		return id, false
	}
	path, err := os.Readlink(base + "/exe")
	if err != nil {
		return id, false
	}
	verified, _, err := processStat(base + "/stat")
	if err != nil || start != verified {
		return id, false
	}
	return processIdentity{path: path, start: start}, true
}

func processStat(path string) (start, state string, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	stat := string(data)
	end := strings.LastIndexByte(stat, ')')
	if end < 0 {
		return "", "", errors.New("invalid process stat name")
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 20 {
		return "", "", errors.New("truncated process stat")
	}
	return fields[19], fields[0], nil
}

// processExited checks the tracked lifetime and allows a leader to exit before its other threads.
func processExited(ev processEvent, id processIdentity) (bool, error) {
	base := "/proc/" + strconv.Itoa(ev.tgid)
	start, state, err := processStat(base + "/stat")
	if errors.Is(err, os.ErrNotExist) || (err == nil && start != id.start) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if ev.pid != ev.tgid && state != "Z" && state != "X" {
		return false, nil
	}
	threads, err := os.ReadDir(base + "/task")
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	exiting := strconv.Itoa(ev.pid)
	for _, thread := range threads {
		if thread.Name() == exiting {
			continue
		}
		_, state, err := processStat(base + "/task/" + thread.Name() + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || (state != "Z" && state != "X") {
			return false, err
		}
	}
	return true, nil
}

// lifecycle matches kernel events to the configured executable paths and live process instances.
type lifecycle struct {
	uid     uint32                  // UID used to scope procfs reads.
	boot    string                  // Boot UUID separates reused kernel timestamps.
	targets map[string]uint8        // Requested launch and termination masks.
	tracked map[int]processIdentity // Matched instances that can produce a termination.
}

// apply updates filters and establishes a baseline only for new termination paths.
func (l *lifecycle) apply(targets map[string]uint8) error {
	newExit := make(map[string]bool)
	for path, mask := range targets {
		if mask&matchTerminate != 0 && l.targets[path]&matchTerminate == 0 {
			newExit[path] = true
		}
	}
	l.targets = targets
	for pid, id := range l.tracked {
		if targets[id.path]&matchTerminate == 0 {
			delete(l.tracked, pid)
		}
	}
	if len(newExit) == 0 {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return fmt.Errorf("read process baseline: %w", err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if id, ok := readProcess(pid, l.uid); ok && newExit[id.path] {
			l.tracked[pid] = id
		}
	}
	return nil
}

// observe reports only executable matches with an identity suitable for deduplication.
func (l *lifecycle) observe(ev processEvent, out *output) error {
	if ev.tgid <= 0 || ev.pid <= 0 {
		return nil
	}
	previous, known := l.tracked[ev.tgid]
	if known && previous.exec >= ev.stamp {
		return nil
	}
	switch ev.kind {
	case procExec:
		id, ok := readProcess(ev.tgid, l.uid)
		if !ok {
			// A vanished process has no reliable executable identity. Retain any
			// known instance so its following exit can still be checked.
			return nil
		}
		delete(l.tracked, ev.tgid)
		id.exec = ev.stamp
		if l.targets[id.path]&matchTerminate != 0 {
			l.tracked[ev.tgid] = id
		}
		if l.targets[id.path]&matchLaunch != 0 {
			return l.emit(out, "application.launch", ev, id)
		}
	case procExit:
		if !known {
			return nil
		}
		exited, err := processExited(ev, previous)
		if err != nil {
			return fmt.Errorf("verify tracked process exit: %w", err)
		}
		if exited {
			delete(l.tracked, ev.tgid)
			return l.emit(out, "application.terminate", ev, previous)
		}
	}
	return nil
}

func (l *lifecycle) emit(out *output, event string, ev processEvent, id processIdentity) error {
	return out.emit("observation", message{
		"event": event, "pid": ev.tgid, "executable": id.path, "instance": id.instance(l.boot),
		"observed_at": float64(time.Now().UnixMicro()) / 1e6,
	})
}
