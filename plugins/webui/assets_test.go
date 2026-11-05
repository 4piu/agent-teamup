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
	// Minification is free to rename the authenticated-path expression; the
	// stable endpoint suffix is the contract carried by the embedded bundle.
	for _, launcherEndpoint := range [][]byte{[]byte("browser-session:alive")} {
		if !bytes.Contains(script, launcherEndpoint) {
			t.Fatalf("room shell omitted launcher endpoint %q", launcherEndpoint)
		}
	}
	if bytes.Contains(script, []byte("browser-presence")) {
		t.Fatal("room shell still opens removed presence stream")
	}
	for _, endpoint := range [][]byte{[]byte("/api/v1/snapshot"), []byte("/api/v1/messages?"), []byte("/unread"), []byte("/inbox:seen"), []byte("/api/v1/session:use"), []byte("/api/v1/events?"), []byte("/api/v1/plugins"), []byte("Idempotency-Key")} {
		if !bytes.Contains(script, endpoint) {
			t.Fatalf("room shell omitted endpoint %q", endpoint)
		}
	}
	// P6 R-5/R-12a/R-46 replace service operations with connected hosts,
	// worker admission, command history and reads of the exact admitted command.
	// Member and command IDs are interpolated, so check their stable route parts.
	for _, endpoint := range [][]byte{[]byte("/api/v1/hosts"), []byte("/api/v1/workers"), []byte("/api/v1/workers/"), []byte("/commands?"), []byte("/commands/")} {
		if !bytes.Contains(script, endpoint) {
			t.Fatalf("room shell omitted worker endpoint %q", endpoint)
		}
	}
	// P6 R-1/R-36/R-46 retain independent mail pause and host/command hints.
	for _, feature := range [][]byte{[]byte("mail_paused"), []byte("host.updated"), []byte("worker.command")} {
		if !bytes.Contains(script, feature) {
			t.Fatalf("room shell omitted worker feature %q", feature)
		}
	}
	for _, removed := range [][]byte{[]byte("/api/v1/services"), []byte("/api/v1/service-commands"), []byte("delivery_paused")} {
		if bytes.Contains(script, removed) {
			t.Fatalf("room shell still contains removed worker feature %q", removed)
		}
	}
	// The mailbox replaced per-delivery state; none of its routes or controls remain.
	for _, removed := range [][]byte{[]byte("/api/v1/deliveries"), []byte("queue:clear"), []byte("inbox-cursor"), []byte("Redeliver"), []byte("send_wait_timeout_ms")} {
		if bytes.Contains(script, removed) {
			t.Fatalf("room shell still contains removed delivery feature %q", removed)
		}
	}
	// P5-2 uses Seen receipts and ordinary messages instead of notices and
	// acknowledgment/summary controls. Keep the retired route suffixes absent.
	for _, removed := range [][]byte{[]byte("/inbox:acknowledge"), []byte("/inbox/summary"), []byte("/notices/"), []byte("/room-actions")} {
		if bytes.Contains(script, removed) {
			t.Fatalf("room shell still contains removed mailbox route %q", removed)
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
	// worker-command form fail in real browsers.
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
