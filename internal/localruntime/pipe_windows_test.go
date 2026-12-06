package localruntime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/storage"
	"golang.org/x/sys/windows"
)

func TestWindowsRoomPipe(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const helper = "TEAMUP_TEST_PIPE_HOLDER"
	if id := os.Getenv(helper); id != "" {
		address, err := Endpoint(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		listener, err := ListenPipe(id, address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		fmt.Fprintln(os.Stdout, "ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	address, err := Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsRoomPipe$")
	child.Env = append(os.Environ(), helper+"="+id)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var waited bool
	t.Cleanup(func() {
		_ = stdin.Close()
		if !waited {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	})
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		ready <- scanner.Scan() && scanner.Text() == "ready"
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("pipe holder did not bind")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pipe holder did not report readiness")
	}
	other, err := ListenPipe(id, address)
	if other != nil {
		other.Close()
	}
	want := "local runtime: another process holds the room's pipe name " + address
	if err == nil || err.Error() != want {
		t.Fatalf("duplicate bind error = %v, want %q", err, want)
	}
	_ = stdin.Close()
	err = child.Wait()
	waited = true
	if err != nil {
		t.Fatal(err)
	}

	listener, err := ListenPipe(id, address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for i := 0; i < 2; i++ {
		peer, err := DialVerified(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		server, err := listener.Accept()
		if err != nil {
			peer.Close()
			t.Fatal(err)
		}
		_ = peer.Close()
		_ = server.Close()
	}
}

func TestWindowsPipeRefusesDifferentAccount(t *testing.T) {
	other, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("dial", func(t *testing.T) {
		id, address := testPipeAddress(t)
		listener, err := ListenPipe(id, address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		connection, err := dialVerified(t.Context(), address, func(pid uint32) (*windows.SID, error) {
			if pid != uint32(os.Getpid()) {
				t.Errorf("server PID = %d, want %d", pid, os.Getpid())
			}
			return other, nil
		})
		if connection != nil {
			connection.Close()
		}
		if err == nil || err.Error() != "local runtime: room pipe peer belongs to another account" {
			t.Fatalf("dial accepted a different SID: %v", err)
		}
	})
	for _, test := range []struct {
		name    string
		prepare func(*testing.T) (string, func(pipeAccountReader) (net.Listener, error))
	}{
		{"room", func(t *testing.T) (string, func(pipeAccountReader) (net.Listener, error)) {
			id, address := testPipeAddress(t)
			return address, func(read pipeAccountReader) (net.Listener, error) {
				return listenPipe(id, address, read)
			}
		}},
		{"managed link", func(t *testing.T) (string, func(pipeAccountReader) (net.Listener, error)) {
			_, room := testPipeAddress(t)
			address, err := ManagedLinkPipeName(room)
			if err != nil {
				t.Fatal(err)
			}
			return address, func(read pipeAccountReader) (net.Listener, error) {
				return listenUserPipe(address, read, "pipe")
			}
		}},
		{"connector", func(t *testing.T) (string, func(pipeAccountReader) (net.Listener, error)) {
			id, _ := testPipeAddress(t)
			address := localNamedPipePrefix + "teamup-agy-v1-fixture-" + id
			return address, func(read pipeAccountReader) (net.Listener, error) {
				return listenUserPipe(address, read, "pipe")
			}
		}},
	} {
		t.Run("accept "+test.name, func(t *testing.T) {
			address, listen := test.prepare(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			attempts := 0
			firstDialed := make(chan struct{})
			listener, err := listen(func(pid uint32) (*windows.SID, error) {
				if pid != uint32(os.Getpid()) {
					t.Errorf("client PID = %d, want %d", pid, os.Getpid())
				}
				attempts++
				if attempts == 1 {
					select {
					case <-firstDialed:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return other, nil
				}
				return project.CurrentUserSID()
			})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			type result struct {
				connection net.Conn
				err        error
			}
			accepted := make(chan result)
			go func() {
				connection, err := listener.Accept()
				select {
				case accepted <- result{connection, err}:
				case <-ctx.Done():
					if connection != nil {
						connection.Close()
					}
				}
			}()
			for i := 0; i < 2; i++ {
				peer, pid, err := DialUserPipe(ctx, address)
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close()
				if pid != uint32(os.Getpid()) {
					t.Fatalf("verified server PID = %d, want %d", pid, os.Getpid())
				}
				if i == 0 {
					close(firstDialed)
				}
			}
			select {
			case result := <-accepted:
				if result.err != nil {
					t.Fatal(result.err)
				}
				defer result.connection.Close()
				if attempts != 2 {
					t.Fatalf("accept handed off the wrong client after %d SID checks", attempts)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestWindowsConnectorPipeRefusesDifferentServerAccount(t *testing.T) {
	id, _ := testPipeAddress(t)
	address := localNamedPipePrefix + "teamup-agy-v1-fixture-" + id
	listener, err := ListenUserPipe(address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if second, err := ListenUserPipe(address); second != nil || err == nil ||
		err.Error() != "local runtime: another process holds the pipe name "+address {
		if second != nil {
			second.Close()
		}
		t.Fatalf("second connector listener: %v", err)
	}
	other, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	connection, pid, err := dialUserPipe(t.Context(), address, func(uint32) (*windows.SID, error) { return other, nil }, "pipe")
	if connection != nil {
		connection.Close()
	}
	var peer *PipePeerError
	if pid != 0 || !errors.As(err, &peer) || peer.Error() != "local runtime: pipe peer belongs to another account" {
		t.Fatalf("connector pipe did not refuse the other account: %v", err)
	}
}

func TestWindowsManagedLinkRefusesDifferentServerAccount(t *testing.T) {
	_, room := testPipeAddress(t)
	path, err := ManagedLinkPipeName(room)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := ListenUserPipe(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	other, err := windows.StringToSid("S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	conn, pid, err := dialUserPipe(t.Context(), path, func(peerPID uint32) (*windows.SID, error) {
		if peerPID != uint32(os.Getpid()) {
			t.Errorf("server PID = %d, want %d", peerPID, os.Getpid())
		}
		return other, nil
	}, "pipe")
	if conn != nil {
		_ = conn.Close()
		t.Fatal("managed link returned a connection to a different account")
	}
	var peer *PipePeerError
	if pid != 0 || !errors.As(err, &peer) || peer.Error() != "local runtime: pipe peer belongs to another account" {
		t.Fatalf("managed link dial = PID %d, %v", pid, err)
	}
}

func testPipeAddress(t *testing.T) (string, string) {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	address, err := Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return id, address
}

func TestWindowsPipeDeadlineErrors(t *testing.T) {
	id, address := testPipeAddress(t)
	listener, err := ListenPipe(id, address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dialled, err := DialVerified(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer dialled.Close()
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()

	for _, end := range []struct {
		name string
		conn net.Conn
		peer net.Conn
	}{{"accepted", accepted, dialled}, {"dialled", dialled, accepted}} {
		t.Run(end.name, func(t *testing.T) {
			t.Run("read", func(t *testing.T) {
				if err := end.conn.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
				var data [1]byte
				_, err := end.conn.Read(data[:])
				if clearErr := end.conn.SetReadDeadline(time.Time{}); clearErr != nil {
					t.Fatal(clearErr)
				}
				checkPipeDeadlineError(t, err)

				result := make(chan error, 1)
				go func() {
					_, err := io.ReadFull(end.conn, data[:])
					result <- err
				}()
				select {
				case err := <-result:
					t.Fatalf("read returned before its peer wrote: %v", err)
				case <-time.After(20 * time.Millisecond):
				}
				if _, err := end.peer.Write([]byte{'x'}); err != nil {
					t.Fatal(err)
				}
				select {
				case err := <-result:
					if err != nil || data[0] != 'x' {
						t.Fatalf("read after clearing deadline: %v, byte = %q", err, data[0])
					}
				case <-time.After(5 * time.Second):
					t.Fatal("read stayed blocked after its peer wrote")
				}
			})
			t.Run("write", func(t *testing.T) {
				if err := end.conn.SetWriteDeadline(time.Now().Add(-time.Second)); err != nil {
					t.Fatal(err)
				}
				_, err := end.conn.Write([]byte{'x'})
				if clearErr := end.conn.SetWriteDeadline(time.Time{}); clearErr != nil {
					t.Fatal(clearErr)
				}
				checkPipeDeadlineError(t, err)
			})
		})
	}
}

func checkPipeDeadlineError(t *testing.T, err error) {
	t.Helper()
	netErr, ok := err.(net.Error)
	if !ok || !netErr.Timeout() || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("pipe deadline error = %T %v, want a network timeout", err, err)
	}
}

func TestWindowsPipeHTTPKeepAlivePreservesRequestContext(t *testing.T) {
	id, address := testPipeAddress(t)
	dir := filepath.Join(t.TempDir(), "db")
	if err := project.MakePrivateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(id, filepath.Join(dir, "room.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec("CREATE TABLE pipe_test (request INTEGER)"); err != nil {
		t.Fatal(err)
	}
	listener, err := ListenPipe(id, address)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := store.DB().ExecContext(r.Context(), "INSERT INTO pipe_test VALUES (1)"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	var dials atomic.Int32
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		dials.Add(1)
		return DialVerified(ctx, address)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for request := 1; request <= 3; request++ {
		response, err := client.Get("http://teamup/")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("request %d: status = %s, body = %q, read error = %v", request, response.Status, body, err)
		}
	}
	var writes int
	if err := store.DB().QueryRow("SELECT COUNT(*) FROM pipe_test").Scan(&writes); err != nil {
		t.Fatal(err)
	}
	if writes != 3 || dials.Load() != 1 {
		t.Fatalf("database writes = %d, pipe dials = %d, want 3 writes over 1 pipe", writes, dials.Load())
	}
}

func TestWindowsExclusiveRenameKeepsExistingTarget(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for name, value := range map[string]string{source: "source", target: "target"} {
		if err := os.WriteFile(name, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RenameExclusive(source, target); !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		t.Fatalf("exclusive rename error = %v", err)
	}
	for name, value := range map[string]string{source: "source", target: "target"} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != value {
			t.Fatalf("%s = %q, %v", name, got, err)
		}
	}
}

func TestWindowsPrivateFolderRejectsAnotherSID(t *testing.T) {
	root := t.TempDir()
	sid, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	unsafeDir := filepath.Join(root, "foreign-access")
	name, err := windows.UTF16PtrFromString(unsafeDir)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;;FA;;;" + sid.String() + ")(A;;GR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		t.Fatal(err)
	}
	want := "local runtime: " + unsafeDir + " must be private to you (owner you or Administrators; access only you, SYSTEM and Administrators)"
	if err := project.MakePrivateDirectory(unsafeDir); err == nil || err.Error() != want {
		t.Fatalf("private directory error = %v, want %q", err, want)
	}
	if err := project.MakePrivateDirectory(filepath.Join(root, "private")); err != nil {
		t.Fatal(err)
	}
}
