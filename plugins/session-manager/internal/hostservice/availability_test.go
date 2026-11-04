package hostservice

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"reflect"
	"testing"
)

type availabilityApp struct {
	serviceApp
	id                    string
	err, candidateErr     error
	model                 string
	candidates            []adapter.Candidate
	reads, candidateReads int
}

func (a *availabilityApp) ID() string { return a.id }
func (a *availabilityApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	a.reads++
	c := a.Static()
	c.Models = []adapter.ModelChoice{{Model: a.model}}
	c.Candidates = a.candidates
	return c, a.err
}
func (a *availabilityApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep"}, ChangeModel: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}
}
func (a *availabilityApp) Candidates(context.Context) ([]adapter.Candidate, error) {
	a.candidateReads++
	return a.candidates, a.candidateErr
}
func TestAdapterFailureIsLocalAndRecoveryUsesOnlyCurrentRead(t *testing.T) {
	good := &availabilityApp{id: config.ClaudeAdapterID, model: "claude-current"}
	bad := &availabilityApp{id: config.CodexAdapterID, model: "stale", err: errors.New("private native failure")}
	fs := map[string]Factory{bad.id: func() adapter.Adapter { return bad }, good.id: func() adapter.Adapter { return good }}
	report, pending := readAdapterCapabilities(context.Background(), "/project", fs, nil)
	if !pending || len(report.Adapters) != 2 {
		t.Fatal(report, pending)
	}
	a, b := report.Adapters[0], report.Adapters[1]
	if a.Adapter != good.id || !a.Available || a.Models[0].Model != "claude-current" {
		t.Fatal(a)
	}
	if b.Adapter != bad.id || b.Available || b.UnavailableReason != "Couldn't read Codex's models." || len(b.Models) != 0 || len(b.Candidates) != 0 || b.DefaultModel != nil || b.DefaultEffort != nil || !b.Capabilities.ChangeModel || b.Autocompact == nil || !reflect.DeepEqual(b.RemoveOptions, []string{"keep"}) {
		t.Fatal(b)
	}
	bad.err = nil
	bad.model = "fresh"
	good.err = errors.New("now Claude fails")
	report, pending = readAdapterCapabilities(context.Background(), "/project", fs, nil)
	if !pending || report.Adapters[0].Available || len(report.Adapters[0].Models) != 0 || !report.Adapters[1].Available || report.Adapters[1].Models[0].Model != "fresh" || report.Adapters[1].UnavailableReason != "" {
		t.Fatal(report)
	}
	good.err = nil
	_, pending = readAdapterCapabilities(context.Background(), "/project", fs, nil)
	if pending {
		t.Fatal("recovery remains pending")
	}
}
func TestCandidateHeartbeatReadsOnlyCandidatesAndKeepsLastOnFailure(t *testing.T) {
	app := &availabilityApp{id: config.CodexAdapterID, model: "pinned"}
	fs := map[string]Factory{app.id: func() adapter.Adapter { return app }}
	report, _ := readAdapterCapabilities(context.Background(), "/project", fs, nil)
	refresh := func() bool {
		var ids []string
		for _, a := range report.Adapters {
			if a.Available {
				ids = append(ids, a.Adapter)
			}
		}
		return applyCandidateRead(&report, readAdapterCandidates(context.Background(), ids, fs))
	}
	if refresh() {
		t.Fatal("unchanged candidates republished")
	}
	app.candidates = []adapter.Candidate{{Conversation: "new", Folder: "/project"}}
	if !refresh() || len(report.Adapters[0].Candidates) != 1 {
		t.Fatal(report)
	}
	app.candidateErr = errors.New("transient list failure")
	app.candidates = nil
	if refresh() || len(report.Adapters[0].Candidates) != 1 || !report.Adapters[0].Available {
		t.Fatal(report)
	}
	if app.reads != 1 || app.candidateReads != 3 || report.Adapters[0].Models[0].Model != "pinned" {
		t.Fatal(app, report)
	}
	report.Adapters[0].Available = false
	refresh()
	if app.candidateReads != 3 {
		t.Fatal("unavailable adapter read")
	}
}
