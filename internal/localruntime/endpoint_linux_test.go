//go:build linux

package localruntime

import (
	"bytes"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

func TestAbstractEndpointExactDerivation(t *testing.T) {
	projectID := endpointTestProjectID(t, 0x10)
	address, err := AbstractEndpoint(projectID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	want := "@teamup-v1-u1000-" + projectID
	if address != want {
		t.Fatalf("address = %q, want %q", address, want)
	}
	if err := ValidateAbstractEndpoint(projectID, 1000, address); err != nil {
		t.Fatal(err)
	}
}

func TestAbstractEndpointRejectsInvalidIDsAndNames(t *testing.T) {
	projectID := endpointTestProjectID(t, 0x11)
	for _, test := range []struct {
		name      string
		projectID string
		euid      int
		address   string
	}{
		{name: "invalid project", projectID: "prj_not-an-id", euid: 1000},
		{name: "negative UID", projectID: projectID, euid: -1},
		{name: "pathname", projectID: projectID, euid: 1000, address: "/tmp/teamup.sock"},
		{name: "wrong UID", projectID: projectID, euid: 1000, address: "@teamup-v1-u1001-" + projectID},
		{name: "wrong project", projectID: projectID, euid: 1000, address: "@teamup-v1-u1000-" + endpointTestProjectID(t, 0x12)},
		{name: "NUL", projectID: projectID, euid: 1000, address: "@teamup-v1-u1000-" + projectID + "\x00"},
		{name: "overlong", projectID: projectID, euid: 1000, address: "@" + strings.Repeat("x", maxAbstractUnixSocketAddressBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.address == "" {
				if _, err := AbstractEndpoint(test.projectID, test.euid); err == nil {
					t.Fatal("invalid endpoint inputs accepted")
				}
				return
			}
			if err := ValidateAbstractEndpoint(test.projectID, test.euid, test.address); err == nil {
				t.Fatal("invalid endpoint address accepted")
			}
		})
	}
}

func TestAbstractEndpointRejectsUIDBeyondLinuxRange(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent a UID beyond uint32 on this platform")
	}
	maxUID := uint64(^uint32(0))
	if _, err := AbstractEndpoint(endpointTestProjectID(t, 0x17), int(maxUID+1)); err == nil {
		t.Fatal("out-of-range UID accepted")
	}
}

func TestAbstractEndpointLengthAndProjectIsolation(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("int cannot represent the maximum Linux UID on this platform")
	}
	maxUID := uint64(^uint32(0))
	first, err := AbstractEndpoint(endpointTestProjectID(t, 0x13), int(maxUID))
	if err != nil {
		t.Fatal(err)
	}
	if len(first) > maxAbstractUnixSocketAddressBytes {
		t.Fatalf("address length = %d, maximum = %d", len(first), maxAbstractUnixSocketAddressBytes)
	}
	second, err := AbstractEndpoint(endpointTestProjectID(t, 0x14), os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	third, err := AbstractEndpoint(endpointTestProjectID(t, 0x15), os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if second == third {
		t.Fatalf("different projects share endpoint %q", second)
	}
}

func TestAbstractEndpointDuplicateBindCloseRebindAndRoundTrip(t *testing.T) {
	address, err := AbstractEndpoint(endpointTestProjectID(t, 0x16), os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err == nil {
		duplicate.Close()
		listener.Close()
		t.Fatal("duplicate abstract endpoint bind succeeded")
	}

	accepted := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			accepted <- acceptErr
			return
		}
		defer connection.Close()
		buffer := make([]byte, 1)
		if _, acceptErr = connection.Read(buffer); acceptErr == nil && buffer[0] == 'x' {
			_, acceptErr = connection.Write([]byte("y"))
		}
		accepted <- acceptErr
	}()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	if _, err = client.Write([]byte("x")); err != nil {
		client.Close()
		listener.Close()
		t.Fatal(err)
	}
	response := make([]byte, 1)
	if _, err = client.Read(response); err != nil || response[0] != 'y' {
		client.Close()
		listener.Close()
		t.Fatalf("round trip response = %q, %v", response, err)
	}
	client.Close()
	select {
	case err := <-accepted:
		if err != nil {
			listener.Close()
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		listener.Close()
		t.Fatal("timed out accepting abstract endpoint connection")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	rebound, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	if err != nil {
		t.Fatalf("rebind after close: %v", err)
	}
	if err := rebound.Close(); err != nil {
		t.Fatal(err)
	}
}

func endpointTestProjectID(t *testing.T, value byte) string {
	t.Helper()
	projectID, err := identity.GenerateFrom("prj", bytes.NewReader(bytes.Repeat([]byte{value}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	return projectID
}
