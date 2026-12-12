package webserver

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
)

func AccessLines(listen string, explicitListen bool, publicScheme string) []string {
	host, port, _ := net.SplitHostPort(listen)
	ip, _ := netip.ParseAddr(host)
	ip = ip.Unmap()
	switch {
	case publicScheme == "" && !ip.IsLoopback():
		lines := []string{fmt.Sprintf("Warning: %s is not a loopback address and serves plain HTTP. Anyone on the network path can read or alter traffic, including pairing codes and browser credentials.", listen)}
		if ip.IsUnspecified() {
			lines = append(lines, fmt.Sprintf("It accepts any host name on port %s: from another machine, use this machine's address.", port))
		}
		return lines
	case publicScheme == "" && !explicitListen:
		return []string{fmt.Sprintf("On a remote machine (SSH, VS Code Remote), forward port %s and open 127.0.0.1:%s; other host names are refused. To reach it directly, set webui.listen_host (teamup config set webui.listen_host 0.0.0.0).", port, port)}
	case publicScheme == "http":
		return []string{"Warning: the public address uses plain HTTP. Anyone on the network path can read or alter traffic, including pairing codes and browser credentials."}
	default:
		return nil
	}
}

// DirectHost returns a local browser address for a wildcard listener.
func DirectHost(listen string, explicitListen bool) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	ip, _ := netip.ParseAddr(host)
	if !ip.IsUnspecified() {
		return listen
	}
	if ip.Is6() && !explicitListen {
		return net.JoinHostPort("::1", port)
	}
	return net.JoinHostPort("127.0.0.1", port)
}

const startupAccessFile = "startup-access.json"

type startupAccess struct {
	Generation
	ExplicitListen bool   `json:"explicit_listen"`
	PublicScheme   string `json:"public_scheme"`
}

// WriteStartupAccess publishes effective startup options before server status.
func WriteStartupAccess(directory string, generation Generation, explicitListen bool, publicScheme string) error {
	return writeDocument(filepath.Join(directory, startupAccessFile), startupAccess{
		Generation: generation, ExplicitListen: explicitListen, PublicScheme: publicScheme,
	})
}

func StartupAccessLines(directory string, status Document) []string {
	file, err := openStatus(filepath.Join(directory, startupAccessFile))
	if err != nil {
		return nil
	}
	defer file.Close()
	var access startupAccess
	if valid, err := decodeDocument(file, &access); err != nil || !valid || !access.Equal(status.Generation()) {
		return nil
	}
	return AccessLines(status.Listen, access.ExplicitListen, access.PublicScheme)
}

func RemoveStartupAccess(directory string) error {
	err := os.Remove(filepath.Join(directory, startupAccessFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
