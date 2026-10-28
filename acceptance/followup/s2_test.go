//go:build acceptance

package followup

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// activeSessions counts the room's open sessions by a read-only query.
func (f *fixture) activeSessions() int {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(f.teamup(), "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM logical_sessions WHERE status = 'active'`).Scan(&n); err != nil {
		f.t.Fatalf("count open sessions: %v", err)
	}
	return n
}

// FUC-3g, explicit direction (A15 Q1, A16, A18): a client whose minimum room
// protocol is 2, talking to a room that states protocol 1, refuses locally with
// the exact sentence, and leaves no open session behind.
func TestFUC3gClientRefusesARoomBelowItsMinimum(t *testing.T) {
	f := newFixtureWithBuild(t, "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2")
	f.up()
	before := f.activeSessions()
	out, errOut, code := f.run("chat", "members")
	text := out + errOut
	if code == 0 || !strings.Contains(text, newerRoomSentence) {
		t.Fatalf("want a non-zero exit and %q; got exit %d:\n%s", newerRoomSentence, code, text)
	}
	if strings.Contains(text, "Restart this app to reconnect") {
		t.Fatalf("a room below the client's minimum must not show the room-newer text:\n%s", text)
	}
	f.waitFor(5*time.Second, func() bool { return f.activeSessions() <= before }, "the refused client's session to be closed")
}

// FUC-3g, connector join arm (A18): the join is refused with the same sentence;
// at most one member is left enrolled, offline; no session stays open.
func TestFUC3gConnectorJoinRefusalLeavesOneOfflineMember(t *testing.T) {
	f := newFixtureWithBuild(t, "-X github.com/4piu/agent-teamup/internal/connectorprotocol.minRoomProtocol=2")
	f.up()
	op := f.sender()
	before := f.activeSessions()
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
	f.waitFor(5*time.Second, func() bool { return f.activeSessions() <= before+1 }, "the refused join's session to be closed (only the test's own operator session may remain)")
}

// FUC-3g, missing field (A16): a bootstrap response without connector_protocol
// means protocol 1, so a client whose minimum is 1 accepts it. A rewriting
// proxy strips the field from every JSON answer between the client and the
// real room.
func TestFUC3gMissingFieldIsProtocolOne(t *testing.T) {
	f := newFixture(t)
	f.up()
	real := f.socket()
	short, err := os.MkdirTemp("", "fu-px-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	proxySocket := filepath.Join(short, "p.sock")
	listener, err := net.Listen("unix", proxySocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	hits := 0
	handler := &httputil.ReverseProxy{
		Director: func(r *http.Request) { r.URL.Scheme, r.URL.Host = "http", "teamup.local" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", real)
		}},
		ModifyResponse: func(resp *http.Response) error {
			hits++
			if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				return nil
			}
			body, _ := io.ReadAll(resp.Body)
			body = bytes.ReplaceAll(body, []byte(`"connector_protocol"`), []byte(`"x_removed_field"`))
			resp.Body = io.NopCloser(bytes.NewReader(body))
			resp.ContentLength = int64(len(body))
			resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
			return nil
		},
	}
	go func() { _ = http.Serve(listener, handler) }()
	// Point the project's runtime record at the proxy for the client's lookup.
	record := filepath.Join(f.teamup(), "run", "runtime.json")
	original, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("fixture precondition: the runtime record: %v", err)
	}
	edited := bytes.Replace(original, []byte(real), []byte(proxySocket), 1)
	if bytes.Equal(edited, original) {
		t.Fatalf("fixture precondition: the runtime record does not name the socket %q:\n%s", real, original)
	}
	if err := os.WriteFile(record, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(record, original, 0o600) })
	out, errOut, code := f.run("chat", "members")
	if hits == 0 {
		t.Fatalf("PRECONDITION NOT MET: the client never reached the rewriting proxy (exit %d):\n%s%s", code, out, errOut)
	}
	if code != 0 || strings.Contains(out+errOut, newerRoomSentence) {
		t.Fatalf("a response without connector_protocol must be read as protocol 1 and accepted; got exit %d:\n%s%s", code, out, errOut)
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
