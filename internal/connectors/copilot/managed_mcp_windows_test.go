package copilot

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
)

func listenManagedMCPTestLink(t *testing.T) (string, net.Listener) {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	room, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	path, err := localruntime.ManagedLinkPipeName(room)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := localruntime.ListenUserPipe(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return path, listener
}

func TestWindowsManagedMCPEndsOnParentEOF(t *testing.T) {
	const childLink = "TEAMUP_TEST_COPILOT_PARENT_EOF_LINK"
	if path := os.Getenv(childLink); path != "" {
		launch := managedlink.Launch{
			Socket: path, Member: "mem_00000000000000000000000000", Nonce: strings.Repeat("b", 64),
			Namespace: "copilot", Subject: "12345678-1234-1234-1234-123456789abc",
		}
		err := RunManagedMCP(context.Background(), io.Discard, launch, strings.Repeat("a", 64), ".")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("managed MCP after EOF: %v", err)
		}
		return
	}

	path, listener := listenManagedMCPTestLink(t)
	hello := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			hello <- err
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = bufio.NewReader(conn).ReadString('\n')
		hello <- err
		// Keep the handshake waiting for welcome until the child closes it.
		_, _ = io.Copy(io.Discard, conn)
	}()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsManagedMCPEndsOnParentEOF$")
	cmd.Env = append(os.Environ(), childLink+"="+path)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	lifetime, err := parentexit.Attach(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer lifetime.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lifetime.Started()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-hello:
		if err != nil {
			_ = cmd.Process.Kill()
			<-done
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("managed MCP exited before EOF: %v", err)
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("managed MCP did not send hello")
	}
	lifetime.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		t.Fatal("managed MCP did not exit within 2 s of parent EOF")
	}
}
