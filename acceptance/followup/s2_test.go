//go:build acceptance

package followup

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/toolchain"
	_ "modernc.org/sqlite"
)

const newerRoomSentence = "This app needs a newer Teamup room. Update Teamup in this project to continue."

// newFixtureWithBuild is newFixture with a core the test builds from the
// repository under test with extra linker flags (the contract's test-build
// hook: -ldflags -X on connectorprotocol variables). The whole project, server
// and clients then run that one build.
func newFixtureWithBuild(t *testing.T, ldflags string) *fixture {
	t.Helper()
	probe := &fixture{t: t}
	if err := os.MkdirAll(scratchParent(), 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(scratchParent(), fmt.Sprintf("variant-core-%d", time.Now().UnixNano()))
	cmd := exec.Command("go", "build", "-ldflags", ldflags, "-o", out, "./cmd/teamup-core")
	cmd.Dir = probe.repoRoot()
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the variant core: %v\n%s", err, combined)
	}
	t.Cleanup(func() { _ = os.Remove(out) })
	digest, err := toolchain.SHA256File(out)
	if err != nil {
		t.Fatal(err)
	}
	oldBinary, oldDigest := binary, os.Getenv("FU_EXPECTED_SHA256")
	binary = out
	_ = os.Setenv("FU_EXPECTED_SHA256", digest)
	defer func() { binary = oldBinary; _ = os.Setenv("FU_EXPECTED_SHA256", oldDigest) }()
	return newFixture(t)
}

// humanPresence is the attached person's presence as the room's members list
// reads it (AT-222: sessions are memory only, so open sessions are no longer
// counted from stored rows; the oracle reads presence and handles instead).
func (f *fixture) humanPresence(handle string) string {
	f.t.Helper()
	for _, m := range f.members(handle) {
		if m.Kind == "human" {
			return m.Presence
		}
	}
	f.t.Fatal("room lists no human member")
	return ""
}

// FUC-3g, explicit direction (A15 Q1, A16, A18): a client whose minimum room
// protocol is 2, talking to a room that states protocol 1, refuses locally with
// the exact sentence, and leaves no open session behind.
func TestFUC3gClientRefusesARoomBelowItsMinimum(t *testing.T) {
	f := newFixtureWithBuild(t, "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2")
	f.up()
	obs := f.operator()
	if got := f.humanPresence(obs); got != "offline" {
		t.Fatalf("fixture precondition: no person is attached before the client runs, got %q", got)
	}
	out, errOut, code := f.run("chat", "members")
	text := out + errOut
	if code == 0 || !strings.Contains(text, newerRoomSentence) {
		t.Fatalf("want a non-zero exit and %q; got exit %d:\n%s", newerRoomSentence, code, text)
	}
	if strings.Contains(text, "Restart this app to reconnect") {
		t.Fatalf("a room below the client's minimum must not show the room-newer text:\n%s", text)
	}
	f.waitFor(5*time.Second, func() bool { return f.humanPresence(obs) == "offline" }, "the refused client to leave no attached person session behind")
}

// FUC-3g, connector join arm (A18): the join is refused with the same sentence;
// at most one member is left enrolled, offline; no session stays open.
func TestFUC3gConnectorJoinRefusalLeavesOneOfflineMember(t *testing.T) {
	f := newFixtureWithBuild(t, "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2")
	f.up()
	op := f.sender()
	host := f.startClaude("5a1c0de0-3a3a-4222-8333-944455566677")
	text, isErr := host.try("join", map[string]any{"session_id": host.id, "idempotency_key": "fu-3g-join"})
	if !isErr || !strings.Contains(text, newerRoomSentence) {
		t.Fatalf("join must fail with %q, got error=%v:\n%s", newerRoomSentence, isErr, text)
	}
	enrolled := 0
	for _, m := range f.members(op) {
		if m.Kind == "agent" {
			enrolled++
			if m.Presence != "offline" {
				t.Fatalf("a member left by the refused join must be offline, got %q", m.Presence)
			}
		}
	}
	if enrolled > 1 {
		t.Fatalf("the refused join left %d agent members, want at most one", enrolled)
	}
	// Only the test's own attached session may remain: the person reads online
	// through it, and the refused join's session left nothing else behind.
	if got := f.humanPresence(op); got != "online" {
		t.Errorf("the person reads online through the test's own session only, got %q", got)
	}
}

// FUC-3g, missing field (A16): a bootstrap response without connector_protocol
// means protocol 1, so a client whose minimum is 1 accepts it. The test is the
// room for this one case: it takes the real room's operator bootstrap answer,
// removes the field, and serves it on the project's endpoint. The client must
// go on to its next request and never print the newer-room sentence.
func TestFUC3gMissingFieldIsProtocolOne(t *testing.T) {
	f := newFixture(t)
	f.up()
	captured := f.do(http.MethodPost, "/v1/sessions/operator", "", protocolField(map[string]any{"attach_human": false}))
	if captured.Status != http.StatusOK && captured.Status != http.StatusCreated {
		t.Fatalf("fixture precondition: capture a bootstrap answer: %d %s", captured.Status, captured.Body)
	}
	var doc map[string]any
	if err := json.Unmarshal(captured.Body, &doc); err != nil {
		t.Fatal(err)
	}
	delete(doc, "connector_protocol")
	delete(doc, "min_connector_protocol")
	stripped, _ := json.Marshal(doc)
	health := map[string]apiResult{}
	for _, path := range []string{"/health", "/health/live", "/health/ready"} {
		health[path] = f.do(http.MethodGet, path, "", nil)
	}
	recordPath := filepath.Join(f.teamup(), "run", "runtime.json")
	rawRecord, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatalf("fixture precondition: the runtime record: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal(rawRecord, &record); err != nil {
		t.Fatal(err)
	}
	endpoint, _ := record["socket_path"].(string)
	f.down()
	ticks, err := localruntime.ProcessStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record["pid"], record["process_start_ticks"], record["state"] = os.Getpid(), ticks, "ready"
	updated, _ := json.Marshal(record)
	listener, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatalf("fixture precondition: serve the project's endpoint %q: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = listener.Close(); _ = os.Remove(recordPath) }) // before the fixture's own cleanup, which must not see our pid
	if err := os.WriteFile(recordPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var paths []string
	go func() {
		_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.Method+" "+r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if answer, ok := health[r.URL.Path]; ok && r.Method == http.MethodGet {
				w.WriteHeader(answer.Status)
				_, _ = w.Write(answer.Body)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/operator" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(stripped)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"stand-in room","details":{}}}`))
		}))
	}()
	out, errOut, code := f.run("chat", "members")
	mu.Lock()
	seen := append([]string(nil), paths...)
	mu.Unlock()
	bootstrapped := false
	for _, p := range seen {
		bootstrapped = bootstrapped || p == "POST /v1/sessions/operator"
	}
	if !bootstrapped {
		t.Fatalf("PRECONDITION NOT MET: the client never bootstrapped against the stand-in room (exit %d, requests %v):\n%s%s", code, seen, out, errOut)
	}
	text := out + errOut
	if strings.Contains(text, newerRoomSentence) || strings.Contains(text, updateSentence) || len(seen) < 2 {
		t.Fatalf("a bootstrap without connector_protocol must be accepted as protocol 1 (client continues past it); requests %v, exit %d:\n%s", seen, code, text)
	}
}

// FUC-8a (F9, P2 A9): the P2 contract states that the 5 s apply bound is a test
// deadline, not a product limit. Read-only check of the design notes.
func TestFUC8aApplyBoundIsATestDeadline(t *testing.T) {
	f := newFixture(t)
	out, err := exec.Command("git", "-C", f.repoRoot(), "rev-parse", "--git-common-dir").Output()
	if err != nil {
		t.Fatal(err)
	}
	common := strings.TrimSpace(string(out))
	if !filepath.IsAbs(common) {
		common = filepath.Join(f.repoRoot(), common)
	}
	path := filepath.Join(filepath.Dir(common), "dev-notes", "implementation", "2026-10-27-p2-config-layer-contract-claude.md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("PRECONDITION NOT MET: the design notes are not readable here: %v", err)
	}
	text := string(data)
	i := strings.Index(text, "**A9 ")
	if i < 0 || !strings.Contains(text[i:], "test deadline") || !strings.Contains(text[i:], "not a product limit") {
		t.Fatalf("%s has no A9 stating the 5 s is a test deadline, not a product limit", path)
	}
}

// FUC-3g, session-closed oracle (A18): the client's handle exists only inside
// the client, so the test serves the room itself for this case. The stand-in
// answers the operator bootstrap with the real answer's shape, naming protocol
// 1; a client whose minimum is 2 must refuse, then close the session it
// opened: DELETE /v1/session carrying exactly the handle the stand-in issued,
// and no later request using it.
func TestFUC3gRefusingClientClosesItsSession(t *testing.T) {
	f := newFixtureWithBuild(t, "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2")
	f.up()
	captured := f.do(http.MethodPost, "/v1/sessions/operator", "", protocolField(map[string]any{"attach_human": false}))
	var doc map[string]any
	if err := json.Unmarshal(captured.Body, &doc); err != nil || captured.Status >= 300 {
		t.Fatalf("fixture precondition: capture a bootstrap answer: %d %s", captured.Status, captured.Body)
	}
	doc["connector_protocol"] = 1
	const issued = "fu-standin-handle-0000000000000000000000000000"
	doc["session_handle"] = issued
	bootstrap, _ := json.Marshal(doc)
	health := map[string]apiResult{}
	for _, path := range []string{"/health", "/health/live", "/health/ready"} {
		health[path] = f.do(http.MethodGet, path, "", nil)
	}
	recordPath := filepath.Join(f.teamup(), "run", "runtime.json")
	rawRecord, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(rawRecord, &record); err != nil {
		t.Fatal(err)
	}
	endpoint, _ := record["socket_path"].(string)
	f.down()
	ticks, err := localruntime.ProcessStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record["pid"], record["process_start_ticks"], record["state"] = os.Getpid(), ticks, "ready"
	updated, _ := json.Marshal(record)
	listener, err := net.Listen("unix", endpoint)
	if err != nil {
		t.Fatalf("fixture precondition: serve the project's endpoint %q: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = listener.Close(); _ = os.Remove(recordPath) })
	if err := os.WriteFile(recordPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	go func() {
		_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calls = append(calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if answer, ok := health[r.URL.Path]; ok && r.Method == http.MethodGet {
				w.WriteHeader(answer.Status)
				_, _ = w.Write(answer.Body)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/operator" {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write(bootstrap)
				return
			}
			if r.Method == http.MethodDelete && r.URL.Path == "/v1/session" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"stand-in room","details":{}}}`))
		}))
	}()
	out, errOut, code := f.run("chat", "members")
	mu.Lock()
	seen := append([]string(nil), calls...)
	mu.Unlock()
	if code == 0 || !strings.Contains(out+errOut, newerRoomSentence) {
		t.Fatalf("want a non-zero exit and %q; got exit %d, calls %v:\n%s%s", newerRoomSentence, code, seen, out, errOut)
	}
	closedAt := -1
	for i, c := range seen {
		if strings.HasPrefix(c, "DELETE /v1/session ") && strings.Contains(c, issued) {
			closedAt = i
		}
	}
	if closedAt < 0 {
		t.Fatalf("the refusing client never closed its session (DELETE /v1/session with the issued handle); calls %v", seen)
	}
	for _, c := range seen[closedAt+1:] {
		if strings.Contains(c, issued) {
			t.Fatalf("the client used its handle after closing the session: %v", seen)
		}
	}
}
