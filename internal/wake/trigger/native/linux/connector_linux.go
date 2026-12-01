package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const (
	procExec = 2
	procExit = 0x80000000
)

// processEvent carries the kernel identity of an exec, exit or subscription response.
type processEvent struct {
	kind   uint32 // Native event type.
	ack    uint32 // Connector acknowledgement token.
	status uint32 // Subscription response errno.
	cpu    uint32 // CPU that serialized this kernel notification.
	seq    uint32 // Order within that CPU's event stream.
	pid    int    // Thread ID named by the kernel.
	tgid   int    // Process ID of that thread group.
	stamp  uint64 // Monotonic kernel timestamp.
}

// decodeEvent reads one kernel netlink datagram for the process connector group.
func decodeEvent(raw []byte) (processEvent, error) {
	var ev processEvent
	order := binary.NativeEndian
	if len(raw) < 52 || int(order.Uint32(raw)) != len(raw) || order.Uint16(raw[4:]) != unix.NLMSG_DONE ||
		order.Uint32(raw[16:]) != 1 || order.Uint32(raw[20:]) != 1 || int(order.Uint16(raw[32:])) != len(raw)-36 {
		return ev, errors.New("invalid process connector message")
	}
	ev.kind = order.Uint32(raw[36:])
	ev.ack = order.Uint32(raw[28:])
	ev.seq, ev.cpu = order.Uint32(raw[24:]), order.Uint32(raw[40:])
	ev.stamp = order.Uint64(raw[44:])
	switch ev.kind {
	case 0:
		if len(raw) < 56 {
			return ev, errors.New("truncated process connector acknowledgement")
		}
		ev.status = order.Uint32(raw[52:])
	case procExec, procExit:
		if len(raw) < 60 {
			return ev, errors.New("truncated process lifecycle message")
		}
		ev.pid, ev.tgid = int(order.Uint32(raw[52:])), int(order.Uint32(raw[56:]))
	}
	return ev, nil
}

func sendControl(fd int, operation, token uint32) error {
	var raw [40]byte
	order := binary.NativeEndian
	order.PutUint32(raw[:], uint32(len(raw)))
	order.PutUint16(raw[4:], unix.NLMSG_DONE)
	order.PutUint32(raw[16:], 1)
	order.PutUint32(raw[20:], 1)
	order.PutUint32(raw[28:], token)
	order.PutUint16(raw[32:], 4)
	order.PutUint32(raw[36:], operation)
	return unix.Sendto(fd, raw[:], 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})
}

// openConnector subscribes with the legacy control format accepted by both old and new kernels.
func openConnector() (*os.File, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_CONNECTOR)
	if err != nil {
		return nil, fmt.Errorf("open process connector: %w", err)
	}
	file := os.NewFile(uintptr(fd), "process connector")
	ok := false
	defer func() {
		if !ok {
			file.Close()
		}
	}()
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("bind process connector: %w", err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_NETLINK, unix.NETLINK_ADD_MEMBERSHIP, 1); err != nil {
		return nil, fmt.Errorf("join process connector group: %w", err)
	}
	var tokenBytes [4]byte
	rand.Read(tokenBytes[:])
	token := binary.NativeEndian.Uint32(tokenBytes[:]) & 0x7fffffff
	if err := sendControl(fd, 1, token); err != nil {
		return nil, fmt.Errorf("subscribe to process connector: %w", err)
	}
	if err := awaitSubscription(file, token+1); err != nil {
		return nil, err
	}
	ok = true
	return file, nil
}

// awaitSubscription checks the kernel response instead of treating a bound socket as proof of support.
func awaitSubscription(file *os.File, token uint32) error {
	fd := int(file.Fd())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(p, max(1, int(time.Until(deadline).Milliseconds())))
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			break
		}
		ev, err := receiveEvent(fd)
		if err != nil {
			return fmt.Errorf("read process connector acknowledgement: %w", err)
		}
		if ev.kind == 0 && ev.ack == token {
			if ev.status != 0 {
				return fmt.Errorf("subscribe to process connector: %w", unix.Errno(ev.status))
			}
			return nil
		}
	}
	return errors.New("process connector did not acknowledge; check kernel support and initial namespaces")
}

func receiveEvent(fd int) (processEvent, error) {
	var raw [4096]byte
	n, _, flags, from, err := unix.Recvmsg(fd, raw[:], nil, unix.MSG_DONTWAIT)
	if err != nil {
		return processEvent{}, err
	}
	if sender, ok := from.(*unix.SockaddrNetlink); !ok || sender.Pid != 0 {
		return processEvent{}, nil
	}
	if flags&unix.MSG_TRUNC != 0 {
		return processEvent{}, errors.New("process connector message exceeds buffer")
	}
	return decodeEvent(raw[:n])
}
