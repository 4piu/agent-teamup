package hostservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/protocol"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type titleNative struct {
	codexadapter.Native
	thread codex.ThreadSummary
}

func (*titleNative) SignedOut(context.Context) (bool, error)                   { return false, nil }
func (n *titleNative) ListModels(context.Context) ([]codex.ModelOption, error) { return nil, nil }
func (n *titleNative) ListThreads(context.Context, string, *string) (codex.ThreadListPage, error) {
	return codex.ThreadListPage{Threads: []codex.ThreadSummary{n.thread}}, nil
}
func (*titleNative) Close(context.Context) error { return nil }

type titleRoom struct {
	*serviceRoom
	received chan teamup.HostCapabilityReport
	validate func(teamup.HostCapabilityReport) error
}

func (r *titleRoom) PutHostReport(_ context.Context, report teamup.HostCapabilityReport) error {
	// Capture bytes as an HTTP peer would, rather than retaining mutable slices.
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	var captured teamup.HostCapabilityReport
	if err := json.Unmarshal(body, &captured); err != nil {
		return err
	}
	r.received <- captured
	if r.validate != nil {
		return r.validate(report)
	}
	return nil
}

func titleSchema(t *testing.T) func(teamup.HostCapabilityReport) error {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(protocol.OpenAPIV1))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:title-test", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("urn:title-test#/components/schemas/CapabilityReport")
	if err != nil {
		t.Fatal(err)
	}
	return func(report teamup.HostCapabilityReport) error {
		body, err := json.Marshal(report)
		if err != nil {
			return err
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		if err != nil {
			return err
		}
		return s.Validate(value)
	}
}

func TestCandidateOwnerPreviewThroughCodexAndCommittedSchema(t *testing.T) {
	b, base, _ := serviceFixture(t)
	const id = "01a18ff8-c39a-7300-9c0c-8500ba913ae5"
	// Owner-shaped onboarding preview: 432 ASCII characters and no native name.
	native := &titleNative{thread: codex.ThreadSummary{ID: id, SessionID: id, Preview: strings.Repeat("p", 432), CWD: "/fixture", Source: json.RawMessage(`"vscode"`)}}
	app := &codexadapter.Adapter{Project: "/fixture", Launch: func(context.Context, codex.LaunchOptions) (codexadapter.Native, error) { return native, nil }}
	room := &titleRoom{serviceRoom: base, received: make(chan teamup.HostCapabilityReport, 16), validate: titleSchema(t)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	report := receive(t, room.received)
	cancel()
	err := receive(t, done)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("host stopped on owner-shaped preview: %v", err)
	}
	if err = room.validate(report); err != nil {
		t.Fatalf("wire report violates committed schema: %v", err)
	}
	got := report.Adapters[0].Candidates
	if len(got) != 1 || got[0].Conversation != id || got[0].Title != strings.Repeat("p", 255)+"…" {
		t.Fatalf("carried preview = %+v", got)
	}
}

func TestCandidateDisplayNormalizationAndIdentityBounds(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"256", strings.Repeat("a", 256), strings.Repeat("a", 256)},
		{"257", strings.Repeat("a", 257), strings.Repeat("a", 255) + "…"},
		{"multibyte", strings.Repeat("é", 254) + "界" + "éé", strings.Repeat("é", 254) + "界…"},
		{"invalid UTF8", "a\xffb", "a�b"},
		{"controls and spaces", " \tfirst\n\x00 \rsecond  ", "first second"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, base, _ := serviceFixture(t)
			app := &availabilityApp{id: "claude-stream-json", model: "kept", candidates: []adapter.Candidate{
				{Conversation: "valid", Folder: "/folder", Title: tc.input},
				{Conversation: strings.Repeat("c", 257), Folder: "/folder"},
				{Conversation: "long-folder", Folder: strings.Repeat("f", 4097)},
				{Conversation: "bad\xffid", Folder: "/folder"},
				{Conversation: "bad-folder", Folder: "/bad\xff"},
				{Conversation: strings.Repeat("é", 256), Folder: strings.Repeat("界", 4096), Title: "boundary"},
			}}
			room := &titleRoom{serviceRoom: base, received: make(chan teamup.HostCapabilityReport, 16), validate: titleSchema(t)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
			report := receive(t, room.received)
			cancel()
			err := receive(t, done)
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatalf("host stopped: %v", err)
			}
			got := report.Adapters[0].Candidates
			if len(got) != 2 || got[0].Title != tc.want || got[0].Conversation != "valid" || got[1].Title != "boundary" {
				t.Fatalf("normalized candidates = %+v", got)
			}
		})
	}
}

type titleLog struct {
	sync.Mutex
	bytes.Buffer
}

func (b *titleLog) Write(p []byte) (int, error) { b.Lock(); defer b.Unlock(); return b.Buffer.Write(p) }
func (b *titleLog) text() string                { b.Lock(); defer b.Unlock(); return b.Buffer.String() }

func TestCandidateRefusalDoesNotStopHostAndRetriesNextHeartbeat(t *testing.T) {
	b, base, _ := serviceFixture(t)
	app := &availabilityApp{id: "claude-stream-json", model: "keep-model", candidates: []adapter.Candidate{
		{Conversation: "native", Folder: "/folder", Title: "normal"},
		{Conversation: "bad-folder", Folder: strings.Repeat("x", 4097)},
	}}
	var logs titleLog
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	room := &titleRoom{serviceRoom: base, received: make(chan teamup.HostCapabilityReport, 16), validate: func(r teamup.HostCapabilityReport) error {
		if len(r.Adapters[0].Candidates) > 0 {
			return &teamup.ResponseError{Status: 400, Code: "invalid_request", Message: "adapters.0.candidates.0.title is invalid"}
		}
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	first := receive(t, room.received)
	select {
	case err := <-done:
		t.Fatalf("candidate refusal stopped host: %v", err)
	case fallback := <-room.received:
		if len(fallback.Adapters[0].Candidates) != 0 || fallback.Adapters[0].Models[0].Model != "keep-model" || !fallback.Adapters[0].Capabilities.ChangeModel {
			t.Fatalf("fallback lost capabilities: %+v", fallback)
		}
	}
	// A successful sanitized report must not erase the full list kept for retry.
	retry := receive(t, room.received)
	if len(first.Adapters[0].Candidates) != 1 || len(retry.Adapters[0].Candidates) != 1 {
		t.Fatal("full list was mutated or not retried")
	}
	receive(t, room.received) // second sanitized report
	cancel()
	if err := receive(t, done); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	want := "Claude Code's conversation list was refused: adapters.0.candidates.0.title is invalid. Adding existing Claude Code conversations is unavailable until it works."
	if !strings.Contains(logs.text(), want) {
		t.Fatalf("missing diagnostic: %s", logs.text())
	}
	if count := strings.Count(logs.text(), "Left out Claude Code conversation bad-folder…: its folder is too long."); count != 1 {
		t.Fatalf("omission diagnostic count = %d, want once per host start: %s", count, logs.text())
	}
}

func TestCandidateContainmentKeepsOtherAdaptersAndRecovers(t *testing.T) {
	_, base, _ := serviceFixture(t)
	refuse := true
	room := &titleRoom{serviceRoom: base, received: make(chan teamup.HostCapabilityReport, 16), validate: func(r teamup.HostCapabilityReport) error {
		if refuse && len(r.Adapters[1].Candidates) > 0 {
			return &teamup.ResponseError{Status: 400, Code: "invalid_request", Message: "adapters.1.candidates.0.title is invalid"}
		}
		return nil
	}}
	input := teamup.HostCapabilityReport{DefaultFolder: "/fixture", Adapters: []teamup.AdapterCapabilities{
		capabilityReport("claude-stream-json", adapter.Capabilities{Candidates: []adapter.Candidate{{Conversation: "claude", Title: "untouched"}}}),
		capabilityReport("codex-app-server", adapter.Capabilities{Candidates: []adapter.Candidate{{Conversation: "codex", Title: "kept for retry"}}, Models: []adapter.ModelChoice{{Model: "same-model"}}}),
	}}
	reporter := &candidateReportClient{Client: room}
	if err := reporter.PutHostReport(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	receive(t, room.received)
	fallback := receive(t, room.received)
	if len(fallback.Adapters[0].Candidates) != 1 || fallback.Adapters[0].Candidates[0].Title != "untouched" || len(fallback.Adapters[1].Candidates) != 0 || fallback.Adapters[1].Models[0].Model != "same-model" {
		t.Fatalf("fallback lost unrelated data: %+v", fallback)
	}
	if !reporter.pending || len(input.Adapters[1].Candidates) != 1 {
		t.Fatal("full list lost before retry")
	}
	refuse = false
	if err := reporter.PutHostReport(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	recovered := receive(t, room.received)
	if reporter.pending || len(recovered.Adapters[1].Candidates) != 1 {
		t.Fatal("accepted full list did not recover")
	}
}

func TestUnrelatedHostRefusalStillFails(t *testing.T) {
	for _, failure := range []*teamup.ResponseError{
		{Status: 400, Code: "invalid_request", Message: "adapters.0.models.0.model is invalid"},
		{Status: 400, Code: "invalid_request", Message: "adapters.0.candidates_extra is invalid"},
		{Status: 403, Code: "not_a_host", Message: "Only a worker host can send this."},
	} {
		t.Run(failure.Message, func(t *testing.T) {
			b, base, app := serviceFixture(t)
			room := &titleRoom{serviceRoom: base, received: make(chan teamup.HostCapabilityReport, 16), validate: func(teamup.HostCapabilityReport) error { return failure }}
			if err := run(context.Background(), b, room, func() adapter.Adapter { return app }); err != failure {
				t.Fatalf("unrelated refusal = %v, want %v", err, failure)
			}
		})
	}
}
