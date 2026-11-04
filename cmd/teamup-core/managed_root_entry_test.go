//go:build linux

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Cross the installed executable, pin check, CLI dispatch, managed runner and
// room discovery. The owned HTTP fixture records attachment before refusing it;
// a link hello alone cannot satisfy this test. No native app or model runs.
func TestManagedRootReachesAttachmentFromEntrypoint(t *testing.T) {
	root, err := os.MkdirTemp("", "mr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	binary := filepath.Join(root, "core")
	build := exec.Command("go", "build", "-o", binary, ".")
	if raw, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, raw)
	}
	bytes, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	info, err := toolchain.ProbeCore(binary)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := toolchain.SHA256File(binary)
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"claude", "codex"} {
		t.Run(app, func(t *testing.T) {
			attached := make(chan struct{}, 1)
			endpoint := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/sessions/agent" {
					select {
					case attached <- struct{}{}:
					default:
					}
				}
				w.WriteHeader(http.StatusForbidden)
			}))
			selected := filepath.Join(endpoint.ProjectRoot, ".teamup", "programs", "core", "teamup-core")
			if err := os.WriteFile(selected, bytes, 0700); err != nil {
				t.Fatal(err)
			}
			doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
				Core: toolchain.Core{Source: "file", SourceRef: binary, Version: info.Version, Commit: info.Commit, BuildTime: info.BuildTime, ExecutableSHA256: digest}}
			if err := toolchain.Create(endpoint.ProjectRoot, doc); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(root, app+".sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := os.Chmod(socket, 0600); err != nil {
				t.Fatal(err)
			}
			peerDone := make(chan struct{})
			go func() {
				defer close(peerDone)
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				var hello any
				if json.NewDecoder(conn).Decode(&hello) == nil {
					_ = json.NewEncoder(conn).Encode(map[string]any{"type": "welcome", "protocol": 1})
					_, _ = io.Copy(io.Discard, conn)
				}
			}()
			namespace := app
			if app == "claude" {
				namespace = "claude-code-session-v1"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, selected, "connector", app, "mcp", "--managed", "--project", endpoint.ProjectRoot)
			cmd.Dir = root // unbound sibling; never the endpoint's project
			cmd.Env = append(os.Environ(), "TEAMUP_MANAGED_LINK="+socket, "TEAMUP_MANAGED_MEMBER=mem_00000000000000000000000000", "TEAMUP_MANAGED_NONCE="+strings.Repeat("a", 64), "TEAMUP_MANAGED_SUBJECT="+namespace+":123e4567-e89b-42d3-a456-426614174000")
			input, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			log, err := os.Create(filepath.Join(root, app+".log"))
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			cmd.Stderr = log
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case <-attached:
			case <-ctx.Done():
				t.Error("explicit project never reached the room attachment endpoint")
			}
			cancel()
			_ = input.Close()
			<-done
			_ = listener.Close()
			<-peerDone
		})
	}
}
