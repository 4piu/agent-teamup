package opencodebootstrap

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

// TestLiveOpenCodeWakeSourceEvidence re-checks, model-free, the native facts
// behind the plugin's wake routing in an installed OpenCode build. OpenCode
// 2.0.x ships as a Bun single-file executable that embeds its minified
// JavaScript, so the probe reads the exact source fragments from the binary;
// it starts nothing and calls no provider. Minified names are build-specific:
// a mismatch means the evidence must be re-derived for that build, not that
// routing is wrong.
func TestLiveOpenCodeWakeSourceEvidence(t *testing.T) {
	path := os.Getenv("TEAMUP_OPENCODE_WAKE_SOURCE_BINARY")
	if path == "" {
		t.Skip("set TEAMUP_OPENCODE_WAKE_SOURCE_BINARY to the installed opencode executable for the model-free wake source probe")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("TEAMUP_OPENCODE_WAKE_SOURCE_BINARY must be absolute")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, fact := range []struct{ meaning, fragment string }{
		{"the plugin's session.prompt is the Session service prompt", `prompt:G.prompt`},
		{"Session.prompt admits the item with the requested delivery", `f("Session.prompt")`},
		{"an omitted delivery defaults to steer", `delivery:U.delivery??"steer"`},
		{"resume (unless false) wakes the session runner", `if(U.resume!==!1)yield*s.wake(UH)`},
		{"wake starts a run when none is active, else marks a pending wake",
			`l=(g,S="input")=>y(()=>{let T=E.get(g);if(T!==void 0){T.pendingWake=T.pendingWake==="input"?"input":S;return}s(g,!1,S)})`},
		{"the runner drains the session inbox", `f("SessionRunner.drain")`},
		{"a continuing turn promotes only steer items; a new turn promotes any input", `e5(p,U,ie||!X?"input":"steer")`},
		{"input promotion falls back to the oldest queued item",
			`if(n!=="input")return;let s=yield*e.select().from(uH).where(xt(_(uH.session_id,E),_(uH.delivery,"queue")))`},
	} {
		if !bytes.Contains(data, []byte(fact.fragment)) {
			t.Errorf("source fact not found (%s): %s", fact.meaning, fact.fragment)
		}
	}
	t.Logf("opencode wake source evidence: path=%s sha256=%x", path, sha256.Sum256(data))
}
