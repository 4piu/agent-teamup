package webserver

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

func TestPageAddresses(t *testing.T) {
	interfaces := []net.Interface{
		{Index: 1, Name: "lo", Flags: net.FlagUp | net.FlagLoopback},
		{Index: 2, Name: "eth0", Flags: net.FlagUp},
		{Index: 3, Name: "docker0", Flags: net.FlagUp},
		{Index: 4, Name: "wlan0"},
		{Index: 5, Name: "tun0", Flags: net.FlagUp},
		{Index: 6, Name: "vEthernet (Default Switch)", Flags: net.FlagUp},
	}
	assigned := map[int][]string{
		1: {"127.0.0.1/8", "::1/128"},
		2: {"192.0.2.20/24", "192.0.2.22/24", "fe80::20/64", "2001:db8::20/64"},
		3: {"172.17.0.1/16", "fd00::1/64"},
		4: {"192.0.2.21/24"},
		5: {"198.51.100.10/24", "fd12::10/64"},
		6: {"172.18.0.1/16"},
	}
	readAddresses := func(iface net.Interface) ([]net.Addr, error) {
		var addresses []net.Addr
		for _, cidr := range assigned[iface.Index] {
			prefix := netip.MustParsePrefix(cidr)
			addresses = append(addresses, &net.IPNet{
				IP: prefix.Addr().AsSlice(), Mask: net.CIDRMask(prefix.Bits(), prefix.Addr().BitLen()),
			})
		}
		return addresses, nil
	}
	for _, test := range []struct {
		name, host, publicURL string
		port                  int
		want                  []string
	}{
		{name: "IPv4 wildcard", host: "0.0.0.0", port: 40301, want: []string{
			"http://127.0.0.1:40301/", "http://192.0.2.20:40301/", "http://192.0.2.22:40301/", "http://198.51.100.10:40301/",
		}},
		{name: "IPv6 wildcard", host: "::", port: 40301, want: []string{
			"http://[::1]:40301/", "http://[2001:db8::20]:40301/", "http://[fd12::10]:40301/",
		}},
		{name: "specific IPv4", host: "127.0.0.1", port: 40301, want: []string{"http://127.0.0.1:40301/"}},
		{name: "specific IPv6", host: "2001:db8::20", port: 40301, want: []string{"http://[2001:db8::20]:40301/"}},
		{name: "public address", host: "0.0.0.0", port: 40301, publicURL: "https://proxy.example/team/",
			want: []string{"https://proxy.example/team/"}},
		{name: "no port", host: "0.0.0.0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			getInterfaces := func() ([]net.Interface, error) {
				if test.name != "IPv4 wildcard" && test.name != "IPv6 wildcard" {
					t.Fatal("only wildcard listeners without a public address need interface enumeration")
				}
				return interfaces, nil
			}
			got := pageAddresses(test.host, test.port, test.publicURL, getInterfaces, readAddresses)
			if !slices.Equal(got, test.want) {
				t.Fatalf("addresses = %v, want %v", got, test.want)
			}
		})
	}
}
