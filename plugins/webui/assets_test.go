package webui

import (
	"bytes"
	"regexp"
	"testing"
)

func TestEmbeddedRoomShellBuild(t *testing.T) {
	t.Helper()
	index, err := assets.ReadFile("assets/index.html")
	if err != nil {
		t.Fatal(err)
	}
	script, err := assets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	styles, err := assets.ReadFile("assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string][]byte{"index": index, "script": script, "styles": styles} {
		if len(value) == 0 {
			t.Fatalf("embedded %s is empty", name)
		}
	}
	for _, expected := range [][]byte{[]byte(`/app.js`), []byte(`/app.css`), []byte(`id="root"`)} {
		if !bytes.Contains(index, expected) {
			t.Fatalf("index omitted %q: %s", expected, index)
		}
	}
	if bytes.Contains(index, []byte("<script>")) || bytes.Contains(index, []byte("javascript:")) {
		t.Fatalf("index contains inline executable content: %s", index)
	}
	// The presence stream lives under the browser's authenticated path, which
	// always ends in "/" (P + "c/" + N + "/"), so the bundle appends the bare
	// suffix to it rather than carrying a leading-slash literal.
	if presence := []byte("authenticatedPath}browser-presence"); !bytes.Contains(script, presence) {
		t.Fatalf("room shell omitted the authenticated presence stream %q", presence)
	}
	for _, endpoint := range [][]byte{[]byte("/api/v1/snapshot"), []byte("/api/v1/messages?"), []byte("/inbox?"), []byte("/inbox:acknowledge"), []byte("/api/v1/session:use"), []byte("/api/v1/events?"), []byte("/api/v1/plugins"), []byte("/api/v1/services"), []byte("/api/v1/service-commands"), []byte("Idempotency-Key")} {
		if !bytes.Contains(script, endpoint) {
			t.Fatalf("room shell omitted endpoint %q", endpoint)
		}
	}
	// The mailbox replaced per-delivery state; none of its routes or controls remain.
	for _, removed := range [][]byte{[]byte("/api/v1/deliveries"), []byte("queue:clear"), []byte("inbox-cursor"), []byte("Redeliver"), []byte("send_wait_timeout_ms")} {
		if bytes.Contains(script, removed) {
			t.Fatalf("room shell still contains removed delivery feature %q", removed)
		}
	}
	// React's own renderer contains a dangerouslySetInnerHTML implementation;
	// the source-level hostile-content test proves this application never calls
	// it. Private Teamup session vocabulary has no reason to enter the bundle.
	if bytes.Contains(script, []byte("session_handle")) || bytes.Contains(script, []byte("socket_path")) {
		t.Fatal("room shell bundle contains a private-session primitive")
	}
	// The launcher deliberately omits unsafe-eval from its CSP. Keep schema
	// validation interpreted so adding a dependency cannot silently make every
	// service-operation form fail in real browsers.
	dynamicCode := regexp.MustCompile(`(?:^|[^A-Za-z0-9_$])(?:new[[:space:]]+Function|Function|eval)[[:space:]]*\(`)
	if dynamicCode.Find(script) != nil {
		t.Fatal("room shell bundle contains dynamic code construction forbidden by CSP")
	}
	entries, err := assets.ReadDir("assets")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("deterministic build contains %d assets, want 3", len(entries))
	}
}
