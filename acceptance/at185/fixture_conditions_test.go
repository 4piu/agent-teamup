//go:build acceptance

package at185

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var continuationLine = regexp.MustCompile(`(?m)^More unread: call inbox with after_sequence=([1-9][0-9]*)\.$`)

func hasIncompleteExcerpt(text, id string) bool {
	return regexp.MustCompile(`(?m)^\[complete: false\]$`).MatchString(text) && strings.Contains(text, "[excerpt: true,") && strings.Contains(text, "read message "+id+"]")
}

func continuationCursor(text string) (int, bool) {
	match := continuationLine.FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	cursor, err := strconv.Atoi(match[1])
	return cursor, err == nil && cursor > 0
}

// Fixture-unit checks only: no room/server/native process/model is started.
func TestFixtureRenderedConditionsUseActualToolText(t *testing.T) {
	const id = "msg_fixture"
	actual := "Members: Owner = mem_fixture\n[" + id + "] 16:59 Owner\nexcerpt\n[complete: false]\n[excerpt: true, 438 bytes in full; read message " + id + "]\n"
	if !hasIncompleteExcerpt(actual, id) {
		t.Fatal("actual rendered incomplete/excerpt/retrieval evidence not recognized")
	}
	if hasIncompleteExcerpt(strings.ReplaceAll(actual, "[complete: false]", "[complete: true]"), id) {
		t.Fatal("complete entry accepted as incomplete")
	}
	if hasIncompleteExcerpt(actual, "msg_other") {
		t.Fatal("retrieval instruction for unrelated ID accepted")
	}
	if hasIncompleteExcerpt(`{"complete":false,"excerpt":true}`, id) {
		t.Fatal("JSON assumption replaced actual tool presentation")
	}
	if cursor, ok := continuationCursor("More unread: call inbox with after_sequence=104.\nAcknowledge only the IDs you have handled."); !ok || cursor != 104 {
		t.Fatal("actual positive continuation cursor lost")
	}
	for _, text := range []string{"More unread: call inbox with after_sequence=0.", `{"has_more":true}`, "No unread messages."} {
		if _, ok := continuationCursor(text); ok {
			t.Fatalf("non-continuation accepted: %s", text)
		}
	}
}

func TestFixtureRetirementBarrierBlocksOnlyReplacementBootstrap(t *testing.T) {
	p := &faultProxy{blockAgentBootstrap: true}
	request := httptest.NewRequest("POST", "http://teamup.local/v1/sessions/agent", nil)
	response := httptest.NewRecorder()
	if !p.rejectBlockedBootstrap(response, request) || response.Code != http.StatusServiceUnavailable || p.blockedBootstraps.Load() != 1 {
		t.Fatal("replacement bootstrap not isolated")
	}
	if p.rejectBlockedBootstrap(httptest.NewRecorder(), httptest.NewRequest("GET", "http://teamup.local/v1/members/member/inbox", nil)) {
		t.Fatal("barrier blocked inbox/state observation")
	}
	p.blockAgentBootstrap = false
	if p.rejectBlockedBootstrap(httptest.NewRecorder(), request) {
		t.Fatal("fresh connector still blocked after release")
	}
}

func TestFixtureManagedControlPathsFitNamedSocketBound(t *testing.T) {
	for _, route := range []string{"claude", "codex"} {
		path := filepath.Join("/tmp/t185-"+strings.Repeat("9", 10), "tu-sm-"+route+"."+strings.Repeat("9", 10), route+"-driver-"+strings.Repeat("f", 32)+".sock")
		if len(path) > 100 {
			t.Fatalf("fixture TMPDIR cannot host supported %s private control path (%d bytes): %s", route, len(path), path)
		}
	}
}

func TestFixtureManagedAliasKeepsActualFilesInsideOwnedLogs(t *testing.T) {
	root, err := os.MkdirTemp(evidenceRoot, "fixture-unit-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	r := &room{t: t, root: root}
	alias := r.managedSocketTemp()
	if target, err := os.Readlink(alias); err != nil || target != filepath.Join(root, "native-control-tmp") {
		t.Fatalf("alias not owned: target=%s err=%v", target, err)
	}
	directory, err := os.MkdirTemp(alias, "tu-sm-claude.")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "probe"), []byte("owned fixture only"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "native-control-tmp", filepath.Base(directory), "probe")); err != nil {
		t.Fatal("control files escaped owned card logs")
	}
}
