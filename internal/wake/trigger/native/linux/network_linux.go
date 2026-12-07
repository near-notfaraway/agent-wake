package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// networkWatch tracks the native network baseline and subsequent routing notifications.
type networkWatch struct {
	conn   *os.File // Socket subscribed to kernel link, address and route multicast groups.
	online bool     // Whether the last observation had a usable default network path.
}

// newNetworkWatch subscribes before reading the baseline so startup cannot invent a recovery.
func newNetworkWatch() (*networkWatch, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	w := &networkWatch{conn: os.NewFile(uintptr(fd), "network route notifications")}
	groups := uint32(unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR |
		unix.RTMGRP_IPV4_ROUTE | unix.RTMGRP_IPV6_ROUTE)
	if err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err == nil {
		w.online, err = networkAvailable()
	}
	if err != nil {
		w.conn.Close()
		return nil, err
	}
	return w, nil
}

func (w *networkWatch) observe(online bool) message {
	restored := !w.online && online
	w.online = online
	if !restored {
		return nil
	}
	return message{"event": "network.online", "instance": rand.Text(),
		"observed_at": float64(time.Now().UnixMicro()) / 1e6}
}

// read blocks on native notifications and refreshes the path only when the kernel reports a change.
func (w *networkWatch) read(ctx context.Context, events chan<- message, failed chan<- error) {
	fd := int(w.conn.Fd())
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	var raw [64 << 10]byte
	for ctx.Err() == nil {
		if _, err := unix.Poll(poll, -1); err != nil {
			if err == unix.EINTR {
				continue
			}
			sendFailure(ctx, failed, fmt.Errorf("wait for network notification: %w", err))
			return
		}
		n, _, flags, from, err := unix.Recvmsg(fd, raw[:], nil, unix.MSG_DONTWAIT)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil || flags&unix.MSG_TRUNC != 0 {
			sendFailure(ctx, failed, fmt.Errorf("read network notification (flags %d): %v", flags, err))
			return
		}
		if sender, ok := from.(*unix.SockaddrNetlink); !ok || sender.Pid != 0 {
			continue
		}
		messages, err := syscall.ParseNetlinkMessage(raw[:n])
		if err != nil {
			sendFailure(ctx, failed, err)
			return
		}
		changed := false
		for _, msg := range messages {
			switch msg.Header.Type {
			case unix.NLMSG_ERROR, unix.NLMSG_OVERRUN:
				sendFailure(ctx, failed, errors.New("network notification stream lost events"))
				return
			case unix.RTM_NEWLINK, unix.RTM_DELLINK, unix.RTM_NEWADDR, unix.RTM_DELADDR, unix.RTM_NEWROUTE, unix.RTM_DELROUTE:
				changed = true
			}
		}
		if !changed {
			continue
		}
		online, err := networkAvailable()
		if err != nil {
			sendFailure(ctx, failed, fmt.Errorf("read network path: %w", err))
			return
		}
		if msg := w.observe(online); msg != nil {
			select {
			case events <- msg:
			case <-ctx.Done():
				return
			}
		}
	}
}

// networkAvailable checks main-table IPv4/IPv6 default routes against live interfaces and addresses.
func networkAvailable() (bool, error) {
	raw, err := syscall.NetlinkRIB(unix.RTM_GETROUTE, unix.AF_UNSPEC)
	if err != nil {
		return false, err
	}
	routes, err := syscall.ParseNetlinkMessage(raw)
	if err != nil {
		return false, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return false, err
	}
	for _, route := range routes {
		if route.Header.Flags&unix.NLM_F_DUMP_INTR != 0 {
			return false, errors.New("network route baseline was interrupted")
		}
		if route.Header.Type != unix.RTM_NEWROUTE {
			continue
		}
		if len(route.Data) < unix.SizeofRtMsg {
			return false, errors.New("truncated network route")
		}
		family := route.Data[0]
		if (family != unix.AF_INET && family != unix.AF_INET6) || route.Data[1] != 0 ||
			route.Data[2] != 0 || route.Data[7] != unix.RTN_UNICAST {
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&route)
		if err != nil {
			return false, err
		}
		table := uint32(route.Data[4])
		var indexes []uint32
		for _, attr := range attrs {
			if (attr.Attr.Type == unix.RTA_OIF || attr.Attr.Type == unix.RTA_TABLE) && len(attr.Value) >= 4 {
				value := binary.NativeEndian.Uint32(attr.Value)
				if attr.Attr.Type == unix.RTA_TABLE {
					table = value
				} else {
					indexes = append(indexes, value)
				}
			}
			if attr.Attr.Type == unix.RTA_MULTIPATH {
				for hops := attr.Value; len(hops) != 0; {
					if len(hops) < 8 {
						return false, errors.New("truncated multipath network route")
					}
					size := int(binary.NativeEndian.Uint16(hops))
					aligned := (size + 3) &^ 3
					if size < 8 || aligned > len(hops) {
						return false, errors.New("invalid multipath network route")
					}
					if hops[2]&(unix.RTNH_F_DEAD|unix.RTNH_F_LINKDOWN) == 0 {
						indexes = append(indexes, binary.NativeEndian.Uint32(hops[4:]))
					}
					hops = hops[aligned:]
				}
			}
		}
		if table != unix.RT_TABLE_MAIN {
			continue
		}
		for _, iface := range interfaces {
			matched := false
			for _, index := range indexes {
				matched = matched || uint32(iface.Index) == index
			}
			if !matched || iface.Flags&net.FlagLoopback != 0 ||
				iface.Flags&(net.FlagUp|net.FlagRunning) != net.FlagUp|net.FlagRunning {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				return false, err
			}
			for _, addr := range addrs {
				if ip, ok := addr.(*net.IPNet); ok && ip.IP.IsGlobalUnicast() &&
					((ip.IP.To4() != nil) == (family == unix.AF_INET)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
