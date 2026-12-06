package claude

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
)

const testManagedMember = "mem_00000000000000000000000000"

func managedLinkServer(t *testing.T, serve func(*net.UnixConn)) managedlink.Launch {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "ml-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "link.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conn *net.UnixConn
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		mu.Lock()
		conn = c
		mu.Unlock()
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		serve(c)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		if conn != nil {
			_ = conn.Close()
		}
		mu.Unlock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("managed link fixture did not stop")
		}
	})
	return managedlink.Launch{Socket: path, Member: testManagedMember, Nonce: strings.Repeat("a", 64), Subject: testSessionID}
}

func acceptManagedHello(t *testing.T, c net.Conn, welcome string) (*json.Decoder, *json.Encoder) {
	t.Helper()
	decoder, encoder := json.NewDecoder(c), json.NewEncoder(c)
	var hello map[string]any
	if err := decoder.Decode(&hello); err != nil {
		t.Errorf("hello: %v", err)
		return nil, nil
	}
	want := map[string]any{"type": "hello", "protocol": float64(1), "member_id": testManagedMember, "launch_nonce": strings.Repeat("a", 64)}
	if !reflect.DeepEqual(hello, want) {
		t.Errorf("hello=%v", hello)
	}
	if _, err := io.WriteString(c, welcome+"\n"); err != nil {
		t.Errorf("welcome: %v", err)
		return nil, nil
	}
	return decoder, encoder
}

type managedPortRoom struct {
	fakeRoom
	starts int
}

func (room *managedPortRoom) OwnMember() connectorchat.Member            { return connectorchat.Member{} }
func (room *managedPortRoom) StartDelivery(localroom.DeliveryPort) error { room.starts++; return nil }

func TestManagedDeliveryPortInstallsOncePerRoom(t *testing.T) {
	room := &managedPortRoom{}
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	connector.room = room
	connector.managedLink = &managedlink.Link{}
	for i := 0; i < 2; i++ {
		if err = connector.startDeliveries(room); err != nil {
			t.Fatal(err)
		}
	}
	if room.starts != 1 {
		t.Fatalf("installed %d native ports", room.starts)
	}
}
