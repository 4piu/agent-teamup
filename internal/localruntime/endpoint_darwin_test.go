package localruntime

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

func TestDarwinEndpointRefusesUnsafeTempDirAndLongPath(t *testing.T) {
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = endpointInTempDir(id, os.Geteuid(), dir)
	if want := fmt.Sprintf("local runtime: user temp folder %s must be owned by you with mode 0700", dir); err == nil || err.Error() != want {
		t.Fatalf("mode refusal = %v, want %q", err, want)
	}
	longDir := filepath.Join(dir, strings.Repeat("x", 104))
	if err := os.Mkdir(longDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = endpointInTempDir(id, os.Geteuid(), longDir)
	path := filepath.Join(longDir, socketPrefix+id+socketSuffix)
	if want := "local runtime: socket path is longer than 103 bytes: " + path; err == nil || err.Error() != want {
		t.Fatalf("length refusal = %v, want %q", err, want)
	}
}

func TestDarwinEndpointUsesUserTempAndVerifiesBothPeers(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	path, err := Endpoint(id, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Dir(path); got == os.Getenv("TMPDIR") {
		t.Fatalf("endpoint trusts TMPDIR: %s", path)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := DialVerified(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := VerifyAcceptedPeer(conn); err != nil {
		t.Fatal(err)
	}
	expected, other := uint32(os.Geteuid()), uint32(os.Geteuid())+1
	err = verifyUnixPeer(conn, expected, func(*net.UnixConn) (uint32, error) { return other, nil })
	if want := fmt.Sprintf("local runtime: peer UID %d does not match effective UID %d", other, expected); err == nil || err.Error() != want {
		t.Fatalf("peer refusal = %v, want %q", err, want)
	}
}

func TestDarwinProcessStartTicks(t *testing.T) {
	first, err := ProcessStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProcessStartTicks(os.Getpid())
	if err != nil || first != second || int64(first) > time.Now().UnixMicro() || first < 1_000_000_000_000_000 {
		t.Fatalf("start ticks = %d, %d (%v)", first, second, err)
	}
}

func TestRenameExclusiveRetainsExistingFiles(t *testing.T) {
	dir := t.TempDir()
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	if err := os.WriteFile(source, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenameExclusive(source, target); !errors.Is(err, os.ErrExist) {
		t.Fatalf("exclusive rename = %v, want existing target", err)
	}
	for _, name := range []string{"source", "target"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != name {
			t.Fatalf("%s = %q, %v", name, data, err)
		}
	}
}
