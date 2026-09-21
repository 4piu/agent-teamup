package webui

import (
	"bytes"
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
	for _, endpoint := range [][]byte{[]byte("/browser-presence"), []byte("/api/v1/snapshot"), []byte("/api/v1/messages?"), []byte("/api/v1/events?")} {
		if !bytes.Contains(script, endpoint) {
			t.Fatalf("room shell omitted endpoint %q", endpoint)
		}
	}
	// React's own renderer contains a dangerouslySetInnerHTML implementation;
	// the source-level hostile-content test proves this application never calls
	// it. Private Teamup session vocabulary has no reason to enter the bundle.
	if bytes.Contains(script, []byte("session_handle")) || bytes.Contains(script, []byte("socket_path")) {
		t.Fatal("room shell bundle contains a private-session primitive")
	}
	entries, err := assets.ReadDir("assets")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("deterministic build contains %d assets, want 3", len(entries))
	}
}
