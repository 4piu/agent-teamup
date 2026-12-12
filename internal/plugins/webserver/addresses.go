package webserver

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// PageAddresses returns the current addresses for a configured or bound listener.
func PageAddresses(host string, port int, publicURL string) []string {
	return pageAddresses(host, port, publicURL, net.Interfaces, func(iface net.Interface) ([]net.Addr, error) {
		return iface.Addrs()
	})
}

func pageAddresses(host string, port int, publicURL string, interfaces func() ([]net.Interface, error), interfaceAddresses func(net.Interface) ([]net.Addr, error)) []string {
	if publicURL != "" {
		return []string{publicURL}
	}
	if port < 1 || port > 65535 || host == "" {
		return nil
	}
	portText := strconv.Itoa(port)
	result := []string{pageURL(loopbackForWildcard(host), portText)}
	listenIP, _ := netip.ParseAddr(host)
	if !listenIP.IsUnspecified() {
		return result
	}
	list, err := interfaces()
	if err != nil {
		return result
	}
	for _, iface := range list {
		if !isPageNetwork(iface) {
			continue
		}
		addresses, err := interfaceAddresses(iface)
		if err != nil {
			continue
		}
		for _, address := range addresses {
			text, _, _ := strings.Cut(address.String(), "/")
			ip, err := netip.ParseAddr(text)
			if err != nil {
				continue
			}
			ip = ip.Unmap()
			switch {
			case listenIP.Is4() && ip.Is4() && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast():
				result = append(result, pageURL(ip.String(), portText))
			case listenIP.Is6() && ip.Is6() && ip.IsGlobalUnicast():
				result = append(result, pageURL(ip.String(), portText))
			}
		}
	}
	return result
}

func isPageNetwork(iface net.Interface) bool {
	if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
		return false
	}
	for _, prefix := range []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "vEthernet"} {
		if strings.HasPrefix(iface.Name, prefix) {
			return false
		}
	}
	return true
}

func pageURL(host, port string) string {
	address := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/"}
	return address.String()
}

// DirectAddress returns the local browser address of a listener.
func DirectAddress(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	return pageURL(loopbackForWildcard(host), port)
}

func loopbackForWildcard(host string) string {
	ip, _ := netip.ParseAddr(host)
	if ip.IsUnspecified() {
		if ip.Is4() {
			return "127.0.0.1"
		}
		return "::1"
	}
	return host
}

// ListenerAddresses uses the listener's bound port and address family.
func ListenerAddresses(listen string) []string {
	host, port, _ := net.SplitHostPort(listen)
	number, _ := strconv.Atoi(port)
	return PageAddresses(host, number, "")
}

// Addresses returns the live list using the server's effective listener and
// public address, without consulting saved settings.
func (document Document) Addresses(directory string) []string {
	access, published := readStartupAccess(directory, document)
	if access.PublicScheme != "" || (!published && document.Address != DirectAddress(document.Listen)) {
		return []string{document.Address}
	}
	return ListenerAddresses(document.Listen)
}
