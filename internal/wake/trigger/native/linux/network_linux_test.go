package main

import (
	"encoding/binary"
	"net"
	"syscall"
	"testing"

	. "github.com/bytedance/mockey"
	. "github.com/smartystreets/goconvey/convey"
)

func TestNetworkWatchObserve(t *testing.T) {
	Convey("Only unavailable-to-available transitions emit network restoration", t, func() {
		for _, baseline := range []bool{false, true} {
			w := networkWatch{online: baseline}
			So(w.observe(baseline), ShouldBeNil)
			So(w.observe(false), ShouldBeNil)
			first := w.observe(true)
			So(first["event"], ShouldEqual, "network.online")
			So(first["instance"], ShouldNotBeEmpty)
			So(first["observed_at"], ShouldBeGreaterThan, 0)
			So(w.observe(true), ShouldBeNil)
			So(w.observe(false), ShouldBeNil)
			next := w.observe(true)
			So(next["instance"], ShouldNotEqual, first["instance"])
		}
	})
}

func TestNetworkAvailable(t *testing.T) {
	PatchConvey("A live default route in either IP family is enough; loopback and link-local addresses are not", t, func() {
		iface := net.Interface{Index: 2, Flags: net.FlagUp | net.FlagRunning}
		Mock(net.Interfaces).To(func() ([]net.Interface, error) { return []net.Interface{iface}, nil }).Build()
		var routes []byte
		Mock(syscall.NetlinkRIB).To(func(int, int) ([]byte, error) { return routes, nil }).Build()
		var addresses []net.Addr
		Mock((*net.Interface).Addrs).To(func(*net.Interface) ([]net.Addr, error) { return addresses, nil }).Build()
		for _, family := range []byte{syscall.AF_INET, syscall.AF_INET6} {
			routes = networkRoute(family, 0, syscall.RT_TABLE_MAIN, syscall.RTN_UNICAST, 2)
			ip := net.ParseIP("192.0.2.10")
			if family == syscall.AF_INET6 {
				ip = net.ParseIP("2001:db8::10")
			}
			addresses = []net.Addr{&net.IPNet{IP: ip}}
			available, err := networkAvailable()
			So(err, ShouldBeNil)
			So(available, ShouldBeTrue)
			Convey("A multipath default route accepts a live next hop", func() {
				routes = networkRoute(family, 0, syscall.RT_TABLE_MAIN, syscall.RTN_UNICAST, 2)
				binary.NativeEndian.PutUint16(routes[30:], syscall.RTA_MULTIPATH)
				binary.NativeEndian.PutUint16(routes[32:], 8)
				routes[34], routes[35] = 0, 0
				routes = append(routes, make([]byte, 4)...)
				binary.NativeEndian.PutUint32(routes, uint32(len(routes)))
				binary.NativeEndian.PutUint16(routes[28:], 12)
				binary.NativeEndian.PutUint32(routes[36:], 2)
				available, err := networkAvailable()
				So(err, ShouldBeNil)
				So(available, ShouldBeTrue)
				routes[34] = 1 // RTNH_F_DEAD.
				available, err = networkAvailable()
				So(err, ShouldBeNil)
				So(available, ShouldBeFalse)
			})
			for _, flags := range []net.Flags{net.FlagUp, net.FlagRunning, net.FlagUp | net.FlagRunning | net.FlagLoopback} {
				iface.Flags = flags
				available, err = networkAvailable()
				So(err, ShouldBeNil)
				So(available, ShouldBeFalse)
			}
			iface.Flags = net.FlagUp | net.FlagRunning
			for _, excluded := range []string{"127.0.0.1", "169.254.1.1", "::1", "fe80::1"} {
				addresses = []net.Addr{&net.IPNet{IP: net.ParseIP(excluded)}}
				available, err = networkAvailable()
				So(err, ShouldBeNil)
				So(available, ShouldBeFalse)
			}
			addresses = []net.Addr{&net.IPNet{IP: ip}}
			for _, raw := range [][]byte{
				nil,
				networkRoute(family, 24, syscall.RT_TABLE_MAIN, syscall.RTN_UNICAST, 2),
				networkRoute(family, 0, syscall.RT_TABLE_LOCAL, syscall.RTN_UNICAST, 2),
				networkRoute(family, 0, syscall.RT_TABLE_MAIN, syscall.RTN_BLACKHOLE, 2),
				networkRoute(family, 0, syscall.RT_TABLE_MAIN, syscall.RTN_UNICAST, 3),
			} {
				routes = raw
				available, err = networkAvailable()
				So(err, ShouldBeNil)
				So(available, ShouldBeFalse)
			}
		}
	})
}

func networkRoute(family, prefix, table, kind byte, iface uint32) []byte {
	raw := make([]byte, syscall.NLMSG_HDRLEN+syscall.SizeofRtMsg+8)
	order := binary.NativeEndian
	order.PutUint32(raw, uint32(len(raw)))
	order.PutUint16(raw[4:], syscall.RTM_NEWROUTE)
	raw[16], raw[17], raw[20], raw[23] = family, prefix, table, kind
	order.PutUint16(raw[28:], 8)
	order.PutUint16(raw[30:], syscall.RTA_OIF)
	order.PutUint32(raw[32:], iface)
	return raw
}
