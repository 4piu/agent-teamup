//go:build acceptance && managedagents

package followup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func nmPageApp(t *testing.T, r *codexRoom, p *nmProvider, member, name, oldModel, oldEffort, model string, effort any, oldUpstream, newUpstream, viewport string) {
	t.Helper()
	t.Cleanup(func() {
		raw, _ := json.MarshalIndent(p.requests(), "", "  ")
		_ = os.WriteFile(filepath.Join(r.f.root, "nm-page-provider-requests.json"), raw, 0600)
	})
	nmQuickMail(t, r)
	p.arm("nextmodel page hold")
	before := len(p.requests())
	r.f.post(r.person, r.channel, member, "nextmodel page hold", nil)
	p.waitEntered(t)
	r.waitSub(member, "running", "busy", 60*time.Second)
	if got := p.requests()[before].Model; got != oldUpstream {
		t.Fatalf("held request model %q want %q", got, oldUpstream)
	}
	_, wait, signal := nmBrowser(t, r.f, map[string]any{"name": name, "member": member, "oldModel": oldModel, "oldEffort": oldEffort, "model": model, "effort": effort, "viewport": viewport})
	c := wait("submitted")["command_id"].(string)
	if r.command(member, c).State != "pending" {
		t.Fatal("held change no longer pending")
	}
	// OpenCode can issue a second request for this same held turn (its title).
	// Every held-turn request must still use the old model.
	for _, q := range p.requests()[before:] {
		if q.Model != oldUpstream {
			t.Fatalf("held-turn request changed model before release: %+v", q)
		}
	}
	checkFirstIdle := nmAuditIdle(t, r.f, member, model, effort)
	letAt := time.Now()
	p.let()
	signal("released")
	wait("applied")
	checkFirstIdle()
	nmPageCompletion(t, r.f, r.owner, member, c)
	// Match the native journey oracle: a wake would request inference after
	// release, before the next addressed message. Pre-release title work is not a turn.
	for _, q := range p.requests()[before:] {
		if time.UnixMilli(q.AtMs).After(letAt) {
			t.Fatalf("change started its own turn after release: %+v", q)
		}
	}
	after := len(p.requests())
	r.f.post(r.person, r.channel, member, "nextmodel page plain", nil)
	r.f.waitFor(90*time.Second, func() bool { return len(p.requests()) > after }, "next addressed message's request")
	if got := p.requests()[after].Model; got != newUpstream {
		t.Fatalf("next request model %q want %q", got, newUpstream)
	}
	r.waitIdle(member, 60*time.Second)
	signal("verified")
	wait("done")
}

func TestNextmodelPageCodex(t *testing.T) {
	for _, viewport := range []string{"desktop", "phone"} {
		t.Run(viewport, func(t *testing.T) {
			r, p := nmCodexRoom(t)
			name := "nm-page-codex"
			m := r.createCodex(name, "auto")
			oldModel, oldEffort := r.pair(m)
			model, effort := r.otherPair("codex-app-server", oldModel, oldEffort)
			for _, candidate := range r.adapters()["codex-app-server"].Models {
				if candidate.Model != oldModel && len(candidate.Efforts) > 0 {
					model, effort = candidate.Model, candidate.Efforts[0]
					break
				}
			}
			nmPageApp(t, r, p, m, name, oldModel, oldEffort, model, effort, oldModel, model, viewport)
		})
	}
}

func TestNextmodelPageOpenCode(t *testing.T) {
	for _, viewport := range []string{"desktop", "phone"} {
		t.Run(viewport, func(t *testing.T) {
			r, p := nmOpenCodeRoom(t)
			name := "nm-page-oc"
			m := r.create(name)
			oldModel, oldEffort := r.pair(m)
			model := r.other(oldModel)
			upstream := func(m string) string {
				if strings.HasSuffix(m, "/fixture2") {
					return nmOCModelB
				}
				return nmOCModelA
			}
			nmPageApp(t, r.codexRoom, p, m, name, oldModel, oldEffort, model, r.effort(model), upstream(oldModel), upstream(model), viewport)
		})
	}
}
