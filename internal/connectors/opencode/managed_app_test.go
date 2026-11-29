package opencode

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AT-345 AG-3: another managed app's connector is this connector under its
// own server name, with the same tools and instruction text; the tools-late
// diagnostic names that app.
func TestManagedServerForAnotherAppKeepsToolsAndInstructions(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	list := func(name string) (*mcp.InitializeResult, map[string]bool) {
		st, ct := mcp.NewInMemoryTransports()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- managedServerFor(room, t.TempDir(), name).Run(ctx, st) }()
		session, err := mcp.NewClient(&mcp.Implementation{Name: "app-test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		defer func() { session.Close(); cancel(); <-done }()
		tools, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tool := range tools.Tools {
			names[tool.Name] = true
		}
		return session.InitializeResult(), names
	}
	opencode, openNames := list("teamup-opencode")
	other, otherNames := list("teamup-antigravity")
	if other.ServerInfo.Name != "teamup-antigravity" || other.ServerInfo.Version != "1" || opencode.ServerInfo.Name != "teamup-opencode" {
		t.Fatalf("server info %+v / %+v", other.ServerInfo, opencode.ServerInfo)
	}
	if other.Instructions != opencode.Instructions || len(otherNames) != 24 || len(openNames) != 24 {
		t.Fatalf("instructions or tools differ: %d %d", len(otherNames), len(openNames))
	}
	for name := range openNames {
		if !otherNames[name] {
			t.Errorf("missing %s", name)
		}
	}
}

func TestManagedCatalogDiagnosticNamesTheApp(t *testing.T) {
	var got []string
	expired := make(chan time.Time, 1)
	expired <- time.Now()
	err := waitManagedCatalogFor(context.Background(), "Antigravity", make(chan struct{}), expired, func(s string) { got = append(got, s) }, func() error { return nil })
	if err != nil || len(got) != 1 || got[0] != "Teamup's tools weren't listed by Antigravity within 10 s; delivering anyway." {
		t.Fatalf("diagnostic=%q err=%v", got, err)
	}
}
