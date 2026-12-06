package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/settings"
)

// The stdio input remains empty: the connector must attach without a model
// call, using the host subject, before it waits for MCP initialization.
func TestManagedEntryAttachesBeforeAnyToolCall(t *testing.T) {
	events := make(chan string, 12)
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		decoder, encoder := json.NewDecoder(c), json.NewEncoder(c)
		var frame map[string]any
		if decoder.Decode(&frame) != nil {
			return
		}
		if frame["type"] != "hello" || frame["member_id"] != testManagedMember {
			t.Errorf("hello=%v", frame)
		}
		events <- "hello"
		_ = encoder.Encode(map[string]any{"type": "welcome", "protocol": 1})
		for {
			if decoder.Decode(&frame) != nil {
				return
			}
			if frame["type"] == "joined" {
				events <- "joined"
			}
			if frame["type"] == "status" {
				events <- "status:" + frame["room"].(string)
			}
		}
	})
	snapshot, err := settings.NewSnapshot(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var policy connectorchat.RoomInstructions
	endpoint := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/sessions/agent":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if r.Header.Get("Authorization") != "" || body["managed_owner"] != nil || body["launch_nonce"] != nil || body["connector_build"] != nil {
				t.Error("predecessor or private authority leaked into attach")
			}
			var namespace, subject string
			if json.Unmarshal(body["subject_namespace"], &namespace) != nil || json.Unmarshal(body["subject_value"], &subject) != nil || namespace != managedSubjectNamespace || subject != testSessionID {
				t.Errorf("subject namespace=%q value=%q", namespace, subject)
			}
			events <- "attach"
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"room_instructions": policy, "session_handle": "ses_managed", "session": map[string]any{"id": "ses_fixture"}, "member": map[string]any{"id": testManagedMember, "authority_epoch": 1}, "channel_ids": []string{}, "instructions": []any{}, "settings": snapshot})
		case r.URL.Path == "/v1/snapshot":
			_ = json.NewEncoder(w).Encode(map[string]any{"room_instructions": policy, "through_sequence": 0, "members": []any{}, "channels": []any{}, "cohorts": []any{}, "instructions": []any{}})
		case r.URL.Path == "/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/client-record"):
			w.Header().Set("Teamup-Revision", "0")
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/messages:summary"):
			_, _ = io.WriteString(w, `{"through_sequence":0,"count":0,"urgent":{"count":0,"oldest_sent_at":null},"normal":{"count":0,"oldest_sent_at":null},"low":{"count":0,"oldest_sent_at":null},"instructions":{"through_sequence":0,"changed":[]}}`)
		case r.Method == "DELETE" && r.URL.Path == "/v1/session":
			events <- "delete"
			w.WriteHeader(204)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	policy.RoomID = endpoint.ProjectID
	discover := func(ctx context.Context, _ string) (runtimecore.Status, error) {
		return runtimecore.Probe(ctx, endpoint.ProjectRoot)
	}
	restore := localroom.ReplaceDiscoveryForTest(discover, discover)
	defer restore()
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- RunManagedMCP(ctx, input, &output, launch, endpoint.ProjectRoot) }()
	for _, want := range []string{"hello", "attach", "joined", "status:connected"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("event=%q want=%q", got, want)
			}
		case err := <-done:
			t.Fatalf("early exit: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// Still no MCP input has been sent; the complete start happened already.
	if output.Len() != 0 {
		t.Fatal("unexpected MCP output before initialization")
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("managed entry did not stop after input EOF")
	}
	seen := map[string]bool{}
	for len(events) > 0 {
		seen[<-events] = true
	}
	if !seen["delete"] {
		t.Fatal("connector exit did not delete its own session")
	}
}

func TestManagedLaunchRequiresHostSubjectNamespace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	values := map[string]string{"TEAMUP_MANAGED_LINK": "/tmp/host-link.sock", "TEAMUP_MANAGED_MEMBER": testManagedMember, "TEAMUP_MANAGED_NONCE": strings.Repeat("a", 64), "TEAMUP_MANAGED_SUBJECT": managedSubjectNamespace + ":" + testSessionID}
	get := func(key string) string { return values[key] }
	if launch, err := managedlink.FromEnvironment(get, managedSubjectNamespace, func(s string) bool { v, e := canonicalSubject(s); return e == nil && v == s }); err != nil || launch.Subject != testSessionID {
		t.Fatalf("launch=%+v err=%v", launch, err)
	}
	for _, subject := range []string{"claude:" + testSessionID, "claude-code-session-v1:invalid"} {
		values["TEAMUP_MANAGED_SUBJECT"] = subject
		if _, err := managedlink.FromEnvironment(get, managedSubjectNamespace, func(s string) bool { v, e := canonicalSubject(s); return e == nil && v == s }); err == nil {
			t.Fatal(fmt.Sprintf("accepted %s", subject))
		}
	}
}

func TestManagedEntryEOFStopsAnInFlightInitialAttach(t *testing.T) {
	launch := managedLinkServer(t, func(c *net.UnixConn) {
		d, _ := acceptManagedHello(t, c, `{"type":"welcome","protocol":1}`)
		if d == nil {
			return
		}
		var frame any
		_ = d.Decode(&frame)
	})
	entered := make(chan struct{})
	discover := func(ctx context.Context, _ string) (runtimecore.Status, error) {
		close(entered)
		<-ctx.Done()
		return runtimecore.Status{}, ctx.Err()
	}
	restore := localroom.ReplaceDiscoveryForTest(discover, discover)
	defer restore()
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunManagedMCP(ctx, input, io.Discard, launch, "/project") }()
	<-entered
	_ = writer.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("input EOF did not stop initial attachment")
	}
}
