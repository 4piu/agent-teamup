package hostservice

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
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
func (a *availabilityApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	a.reads++
	if a.err == context.DeadlineExceeded {
		<-ctx.Done()
		return adapter.Capabilities{}, ctx.Err()
	}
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
	if b.Adapter != bad.id || b.Available || b.UnavailableReason != "Couldn't read Codex's models. Try again in a moment." || len(b.Models) != 0 || len(b.Candidates) != 0 || b.DefaultModel != nil || b.DefaultEffort != nil || !b.Capabilities.ChangeModel || b.Autocompact == nil || !reflect.DeepEqual(b.RemoveOptions, []string{"keep"}) {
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

func TestCapabilityReportExplainsUnavailableApps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		factories := map[string]Factory{}
		reasons := map[string]string{}
		for _, tc := range []struct {
			id     string
			err    error
			reason string
		}{
			{config.CodexAdapterID, fmt.Errorf("native probe: %w", adapter.ErrSignedOut), "Codex isn't signed in. Sign in to Codex, then try again."},
			{config.ClaudeAdapterID, errors.New("native failure"), "Couldn't read Claude Code's models. Try again in a moment."},
			{config.OpenCodeAdapterID, context.DeadlineExceeded, "Couldn't read OpenCode's models. Try again in a moment."},
		} {
			factories[tc.id] = func() adapter.Adapter { return &availabilityApp{id: tc.id, model: "stale", err: tc.err} }
			reasons[tc.id] = tc.reason
		}
		started := time.Now()
		report, pending := readAdapterCapabilities(context.Background(), "/project", factories, nil)
		if !pending || len(report.Adapters) != len(reasons) || time.Since(started) != 15*time.Second {
			t.Fatal(report, pending, time.Since(started))
		}
		for _, item := range report.Adapters {
			if item.Available || item.Models == nil || len(item.Models) != 0 || item.UnavailableReason != reasons[item.Adapter] {
				t.Errorf("unexpected report for %s: %+v", item.Adapter, item)
			}
		}
	})
}

type lateSignedOutApp struct{ availabilityApp }

func (*lateSignedOutApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	<-ctx.Done()
	return adapter.Capabilities{}, adapter.ErrSignedOut
}

func TestCapabilityReportUsesDeadlineOverLateSignedOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &lateSignedOutApp{availabilityApp{id: config.CodexAdapterID}}
		factories := map[string]Factory{app.id: func() adapter.Adapter { return app }}
		report, pending := readAdapterCapabilities(context.Background(), "/project", factories, nil)
		item := report.Adapters[0]
		if !pending || item.Available || item.UnavailableReason != "Couldn't read Codex's models. Try again in a moment." {
			t.Fatalf("unexpected report for expired read: %+v", item)
		}
	})
}
