package codexadapter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// The notifications are F-LIMIT2's recorded frames (codex-cli 0.165.0), with
// the redacted IDs replaced by this package's test IDs.
const (
	refusalMessage = "You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to purchase more credits or try again at 11:40 PM."
	nullPush       = `{"rateLimits":{"limitId":"codex","limitName":null,"normalModelSlug":null,"primary":null,"secondary":null,"credits":null,"individualLimit":null,"spendControlReached":null,"planType":null,"rateLimitReachedType":null}}`
	fullPush       = `{"rateLimits":{"limitId":"codex","limitName":null,"normalModelSlug":null,"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1793940000},"secondary":{"usedPercent":24,"windowDurationMins":10080,"resetsAt":1794500000},"credits":null,"individualLimit":null,"spendControlReached":null,"planType":null,"rateLimitReachedType":"rate_limit_reached"}}`
)

func refusalErrorParams() string {
	return `{"error":{"message":"` + refusalMessage + `","codexErrorInfo":"usageLimitExceeded","additionalDetails":null,"misalignment":null},"willRetry":false,"threadId":"` + threadID + `","turnId":"` + turnID + `"}`
}
func completedParams(status, errorJSON string) string {
	return `{"threadId":"` + threadID + `","turn":{"id":"` + turnID + `","rootTurnId":"` + turnID + `","items":[],"itemsView":"notLoaded","status":"` + status + `","error":` + errorJSON + `,"startedAt":1793936129,"completedAt":1793936129,"durationMs":377}}`
}
func refusedError() string {
	return `{"message":"` + refusalMessage + `","codexErrorInfo":"usageLimitExceeded","additionalDetails":null,"misalignment":null}`
}
func startedParams() string {
	return `{"threadId":"` + threadID + `","turn":{"id":"` + turnID + `","status":"inProgress","items":[]}}`
}

type limitNative struct {
	*notifyingNative
	read    codex.RateLimitsRead
	readErr error
	reads   int
}

func (n *limitNative) ReadRateLimits(context.Context) (codex.RateLimitsRead, error) {
	n.reads++
	return n.read, n.readErr
}

func at(seconds int64) *time.Time { t := time.Unix(seconds, 0).UTC(); return &t }

func window(bucket, slot string, minutes int64, used float64, reset *time.Time) codex.RuntimeLimitWindow {
	return codex.RuntimeLimitWindow{BucketID: bucket, Slot: slot, Kind: map[int64]string{300: "five_hour", 10080: "weekly"}[minutes], WindowMinutes: minutes, UsedPercent: used, ResetsAt: reset, ObservedAt: time.Now().UTC(), Source: "codex.app_server"}
}

type harness struct {
	t      *testing.T
	n      *limitNative
	a      *Adapter
	events <-chan adapter.Event
	seq    uint64
}

func startHarness(t *testing.T, read codex.RateLimitsRead, readErr error) *harness {
	t.Helper()
	n := &limitNative{notifyingNative: &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification)}, read: read, readErr: readErr}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(context.Background(), l.Subject) })
	h := &harness{t: t, n: n, a: a, events: events}
	if got := h.next(); got.Kind != adapter.Idle {
		t.Fatalf("%+v", got)
	}
	return h
}
func (h *harness) send(method, params string) {
	h.t.Helper()
	h.seq++
	h.n.notices <- codex.Notification{Sequence: h.seq, Method: method, Params: json.RawMessage(params)}
}
func (h *harness) next() adapter.Event {
	h.t.Helper()
	select {
	case e := <-h.events:
		return e
	case <-time.After(2 * time.Second):
		h.t.Fatal("no event")
		return adapter.Event{}
	}
}

func TestUsageLimitRefusalIsLimitedWithReadResetRequestAndFrames(t *testing.T) {
	read := codex.RateLimitsRead{Windows: []codex.RuntimeLimitWindow{
		window("codex", "primary", 300, 100, at(1793940000)),
		window("codex", "secondary", 10080, 100, at(1794500000)),
		window("other", "primary", 300, 40, at(1799999999)),
	}}
	h := startHarness(t, read, nil)
	if err := h.a.Land(context.Background(), "request-1", "mail"); err != nil {
		t.Fatal(err)
	}
	h.send("turn/started", startedParams())
	if got := h.next(); got.Kind != adapter.Busy {
		t.Fatalf("%+v", got)
	}
	h.send("error", refusalErrorParams())
	h.send("turn/completed", completedParams("failed", refusedError()))
	limits := h.next()
	if limits.Kind != adapter.Limits || len(limits.Windows) != 3 {
		t.Fatalf("%+v", limits)
	}
	limited := h.next()
	if limited.Kind != adapter.Limited || limited.RequestID != "request-1" || !limited.ResetAt.Equal(time.Unix(1794500000, 0)) || limited.TraceNote != "" {
		t.Fatalf("%+v", limited)
	}
	if len(limited.RawFrames) != 3 {
		t.Fatalf("%d frames", len(limited.RawFrames))
	}
	for i, method := range []string{"turn/started", "error", "turn/completed"} {
		var frame struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(limited.RawFrames[i], &frame); err != nil || frame.Method != method {
			t.Fatalf("frame %d: %s", i, limited.RawFrames[i])
		}
	}
	if h.n.reads != 1 {
		t.Fatal(h.n.reads)
	}
	// The turn is over: the adapter takes the next landing.
	if err := h.a.Land(context.Background(), "request-2", "mail"); err != nil {
		t.Fatal(err)
	}
}

func TestUsageNotAllowedUsesTheLatestResetOfAllWindows(t *testing.T) {
	no := false
	read := codex.RateLimitsRead{OrdinaryUsageAllowed: &no, Windows: []codex.RuntimeLimitWindow{
		window("codex", "primary", 300, 99, at(1793940000)),
		window("codex", "secondary", 10080, 40, at(1794500000)),
	}}
	h := startHarness(t, read, nil)
	h.send("turn/started", startedParams())
	h.next()
	h.send("turn/completed", completedParams("failed", refusedError()))
	h.next() // Limits
	if got := h.next(); got.Kind != adapter.Limited || !got.ResetAt.Equal(time.Unix(1794500000, 0)) {
		t.Fatalf("%+v", got)
	}
}

func TestUsageLimitResetIsZeroWithoutAFullWindowOrWithAFailedRead(t *testing.T) {
	cases := map[string]struct {
		read    codex.RateLimitsRead
		err     error
		note    string
		windows bool
	}{
		"no window at 100": {read: codex.RateLimitsRead{Windows: []codex.RuntimeLimitWindow{window("codex", "primary", 10080, 76, at(1794117663))}}, windows: true},
		"no windows":       {read: codex.RateLimitsRead{}},
		"failed read":      {err: errors.New("account read refused"), note: "account read refused"},
		"late read":        {err: context.DeadlineExceeded, note: "deadline"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := startHarness(t, c.read, c.err)
			h.send("turn/started", startedParams())
			h.next()
			h.send("turn/completed", completedParams("failed", refusedError()))
			if c.windows {
				if got := h.next(); got.Kind != adapter.Limits {
					t.Fatalf("%+v", got)
				}
			}
			got := h.next()
			if got.Kind != adapter.Limited || !got.ResetAt.IsZero() || got.RequestID != "" {
				t.Fatalf("%+v", got)
			}
			if (c.note == "") != (got.TraceNote == "") || !strings.Contains(got.TraceNote, c.note) {
				t.Fatalf("note %q want %q", got.TraceNote, c.note)
			}
		})
	}
}

func TestOtherTurnEndsAreIdleAndReadNothing(t *testing.T) {
	for name, completed := range map[string]string{
		"free turn":         completedParams("completed", "null"),
		"other failure":     completedParams("failed", `{"message":"boom","codexErrorInfo":"other","additionalDetails":null,"misalignment":null}`),
		"failure no detail": completedParams("failed", "null"),
		"interrupted":       completedParams("interrupted", "null"),
		"limit but ok":      completedParams("completed", refusedError()),
	} {
		t.Run(name, func(t *testing.T) {
			h := startHarness(t, codex.RateLimitsRead{}, errors.New("must not be read"))
			h.send("turn/started", startedParams())
			h.next()
			h.send("turn/completed", completed)
			if got := h.next(); got.Kind != adapter.Idle || got.RequestID != "" {
				t.Fatalf("%+v", got)
			}
			if h.n.reads != 0 {
				t.Fatal("read the account")
			}
		})
	}
}

func TestRateLimitsPushesAreReportedAsWindows(t *testing.T) {
	h := startHarness(t, codex.RateLimitsRead{}, nil)
	h.send("account/rateLimits/updated", nullPush)
	h.send("account/rateLimits/updated", fullPush)
	got := h.next() // the null push reported nothing: the first event is the full push's
	if got.Kind != adapter.Limits || len(got.Windows) != 2 {
		t.Fatalf("%+v", got)
	}
	primary, secondary := got.Windows[0], got.Windows[1]
	if primary.BucketID != "codex" || primary.BucketLabel != "" || primary.Slot != "primary" || primary.Kind != "five_hour" || primary.WindowMinutes != 300 || primary.UsedPercent != 100 || !primary.ResetsAt.Equal(time.Unix(1793940000, 0)) || primary.Source != "codex.app_server" || primary.ObservedAt.IsZero() {
		t.Fatalf("%+v", primary)
	}
	if secondary.Slot != "secondary" || secondary.Kind != "weekly" || secondary.WindowMinutes != 10080 || secondary.UsedPercent != 24 {
		t.Fatalf("%+v", secondary)
	}
	h.send("account/rateLimits/updated", nullPush)
	h.send("turn/started", startedParams())
	if got := h.next(); got.Kind != adapter.Busy {
		t.Fatalf("a null push reported %+v", got)
	}
}

func TestTurnTraceKeepsTheNewestFramesWithinTheCap(t *testing.T) {
	var trace turnTrace
	big := json.RawMessage(`"` + strings.Repeat("x", 100<<10) + `"`)
	for i := 0; i < 5; i++ {
		trace.add(codex.Notification{Method: "m", Params: big})
	}
	if len(trace.frames) != 2 || trace.size > maximumTurnTrace {
		t.Fatalf("%d frames, %d bytes", len(trace.frames), trace.size)
	}
}
