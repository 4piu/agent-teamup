package opencodeadapter

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

// The frames are OpenCode 2.2.5's own (F-LIMIT2), with the redacted IDs
// replaced by this package's test IDs and the message ID the fake prompt returns.
const (
	enqueuedFrame  = `data: {"id":"evt_4","created":1793936140975,"type":"session.inbox.enqueued","location":{"directory":"/work"},"data":{"inboxID":"msg_fake","sessionID":"` + sid + `","item":{"type":"user","payload":{"text":"mail"},"delivery":"queue"}},"durable":{"seq":1}}` + "\n\n"
	startedFrame   = `data: {"id":"evt_6","created":1793936140978,"type":"session.execution.started","data":{"sessionID":"` + sid + `"},"durable":{"seq":2}}` + "\n\n"
	deliveredFrame = `data: {"id":"evt_8","created":1793936140986,"type":"session.inbox.delivered","location":{"directory":"/work"},"data":{"sessionID":"` + sid + `","inboxID":"msg_fake"},"durable":{"seq":4}}` + "\n\n"
	stepFrame      = `data: {"id":"evt_9","created":1793936141004,"type":"session.step.started","location":{"directory":"/work"},"data":{"sessionID":"` + sid + `","agent":"build","model":{"id":"model-a","providerID":"owned-fixture","variant":"default"}},"durable":{"seq":5}}` + "\n\n"
	freeError      = `{"type":"provider.free-limit","message":"Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models.","status":429}`
	rateError      = `{"type":"provider.rate-limit","message":"F-LIMIT2 synthetic rate limit","status":429,"retryAfterMs":2000}`
)

func failedFrame(created int64, errorJSON string) string {
	return `data: {"id":"evt_12","created":` + itoa(created) + `,"type":"session.execution.failed","data":{"sessionID":"` + sid + `","error":` + errorJSON + `},"durable":{"seq":7}}` + "\n\n"
}
func itoa(n int64) string {
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}
func refusedStream(created int64, errorJSON string) string {
	retry := `data: {"id":"evt_26","created":1793936141420,"type":"session.retry.scheduled","data":{"sessionID":"` + sid + `","attempt":2,"at":1793936143769,"error":` + rateError + `}}` + "\n\n"
	return `data: {"type":"server.connected","data":{}}` + "\n\n" + enqueuedFrame + startedFrame + deliveredFrame + stepFrame + retry + failedFrame(created, errorJSON)
}

// refuse lands one request, feeds the recorded stream and returns the events
// that follow the landing's Busy.
func waitUsageRead(t *testing.T, f *fakeNative) {
	t.Helper()
	select {
	case <-f.usageReads:
	case <-time.After(2 * time.Second):
		t.Fatal("missing usage read")
	}
}

func refuse(t *testing.T, f *fakeNative, stream string) (adapter.Event, *Adapter) {
	t.Helper()
	a := fakeAdapter(t, f)
	es, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Stop(context.Background(), launch().Subject) })
	event(t, es, adapter.Idle)
	waitUsageRead(t, f) // initial read
	if err := a.Land(context.Background(), "request-1", "mail"); err != nil {
		t.Fatal(err)
	}
	feedExecutionStream(t, f, stream)
	var kinds []adapter.EventKind
	for {
		select {
		case e := <-es:
			kinds = append(kinds, e.Kind)
			if e.Kind == adapter.Limited || e.Kind == adapter.Idle || e.Kind == adapter.Error {
				if e.Kind == adapter.Idle {
					t.Fatalf("%v then %+v", kinds, e)
				}
				waitUsageRead(t, f) // the turn ended
				return e, a
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no result; got %v", kinds)
		}
	}
}

func TestEveryLimitFailureIsLimitedWithItsResetRequestAndFrames(t *testing.T) {
	failedAt := int64(1793936224212)
	goMeters := map[string]opencode.UsageMeter{
		"rolling": {Limited: false, ResetsAt: time.UnixMilli(1793954140944)},
		"weekly":  {Limited: true, ResetsAt: time.UnixMilli(1794182400000)},
		"monthly": {Limited: true, ResetsAt: time.UnixMilli(1794727721000)},
	}
	quotaError := strings.Replace(freeError, "provider.free-limit", "provider.quota", 1)
	cases := []struct {
		name, errorJSON string
		usage           opencode.Usage
		reset           time.Time
	}{
		{"free limit", freeError, opencode.Usage{Go: goMeters}, time.UnixMilli(1794727721000)},
		{"quota", quotaError, opencode.Usage{Go: goMeters}, time.UnixMilli(1794727721000)},
		{"rate limit", rateError, opencode.Usage{Go: goMeters}, time.UnixMilli(failedAt + 2000)},
		{"free limit, no meter limited", freeError, opencode.Usage{Go: map[string]opencode.UsageMeter{"weekly": {ResetsAt: time.UnixMilli(1794182400000)}}}, time.Time{}},
		{"free limit, data null", freeError, opencode.Usage{}, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			f.usage = c.usage
			e, _ := refuse(t, f, refusedStream(failedAt, c.errorJSON))
			if !e.ResetAt.Equal(c.reset) || e.RequestID != "request-1" || e.TraceNote != "" || len(f.usageReads) != 0 {
				t.Fatalf("%+v reads=%d", e, len(f.usageReads))
			}
			// Frames run from the execution's start to its failure, in order.
			var types []string
			for _, frame := range e.RawFrames {
				s := string(frame)
				types = append(types, s[strings.Index(s, `"type":"`)+8:][:strings.Index(s[strings.Index(s, `"type":"`)+8:], `"`)])
			}
			if got := strings.Join(types, ","); got != "session.execution.started,session.inbox.delivered,session.step.started,session.retry.scheduled,session.execution.failed" {
				t.Fatal(got)
			}
		})
	}
}

func TestLimitedResetIsZeroWhenTheUsageReadFails(t *testing.T) {
	for name, err := range map[string]error{"failed": errors.New("OpenCode API request failed"), "late": context.DeadlineExceeded} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.usageErr = err
			e, _ := refuse(t, f, refusedStream(1793936224212, freeError))
			if !e.ResetAt.IsZero() || !strings.Contains(e.TraceNote, err.Error()) {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func TestRateLimitWithoutRetryAfterHasNoReset(t *testing.T) {
	f := newFake()
	e, _ := refuse(t, f, refusedStream(1793936224212, `{"type":"provider.rate-limit","message":"slow down","status":429}`))
	if !e.ResetAt.IsZero() || len(f.usageReads) != 0 {
		t.Fatalf("%+v", e)
	}
}

func TestOtherFailuresAreIdle(t *testing.T) {
	f := newFake()
	a := fakeAdapter(t, f)
	es, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), launch().Subject)
	event(t, es, adapter.Idle)
	waitUsageRead(t, f) // initial read
	feedExecutionStream(t, f, `data: {"type":"server.connected","data":{}}`+"\n\n"+startedFrame+failedFrame(1793936224212, `{"type":"provider.invalid-request","message":"fake harness error","status":400}`))
	event(t, es, adapter.Busy)
	event(t, es, adapter.Idle)
	waitUsageRead(t, f) // the ordinary failure triggered its periodic reading
}

const (
	// The recorded 402 failure of 2026-11-29 (AT-346), message shortened.
	payAsYouGoMessage = "Insufficient balance. This request is pay-as-you-go, billed to OpenCode Models credits. OpenCode Go covers only requests to the OpenCode Go provider."
	quota402Error     = `{"type":"provider.quota","message":"` + payAsYouGoMessage + `","status":402}`
)

func assertRefused(t *testing.T, a *Adapter, e adapter.Event, message string) {
	t.Helper()
	var refused *adapter.ModelRefusedError
	if e.Kind != adapter.Error || e.RequestID != "request-1" || !errors.As(e.Err, &refused) || refused.Message != message ||
		a.Classify(e.Err) != adapter.ModelRefused || len(e.RawFrames) == 0 {
		t.Fatalf("%+v", e)
	}
}

func TestQuota402IsAModelRefusalRegardlessOfUsage(t *testing.T) { // U-1
	f := newFake()
	f.usage = opencode.Usage{Go: map[string]opencode.UsageMeter{"weekly": {Limited: true, ResetsAt: time.UnixMilli(1794182400000)}}}
	e, a := refuse(t, f, refusedStream(1793936224212, quota402Error))
	assertRefused(t, a, e, payAsYouGoMessage)
	if len(f.usageReads) != 0 {
		t.Fatal(len(f.usageReads))
	}
}

func TestQuotaWithoutA402IsAModelRefusalOnlyWhenTheReadShowsNoLimit(t *testing.T) { // U-2
	quota := strings.Replace(freeError, "provider.free-limit", "provider.quota", 1)
	idle := map[string]opencode.UsageMeter{"weekly": {ResetsAt: time.UnixMilli(1794182400000)}}
	limited := map[string]opencode.UsageMeter{"weekly": {Limited: true, ResetsAt: time.UnixMilli(1794182400000)}}
	t.Run("limited meter", func(t *testing.T) {
		f := newFake()
		f.usage = opencode.Usage{Go: limited}
		e, _ := refuse(t, f, refusedStream(1793936224212, quota))
		if e.Kind != adapter.Limited || !e.ResetAt.Equal(time.UnixMilli(1794182400000)) {
			t.Fatalf("%+v", e)
		}
	})
	for name, usage := range map[string]opencode.Usage{"no limited meter": {Go: idle}, "data null": {}} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.usage = usage
			e, a := refuse(t, f, refusedStream(1793936224212, quota))
			assertRefused(t, a, e, "Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models.")
		})
	}
	t.Run("failed read", func(t *testing.T) {
		f := newFake()
		f.usageErr = errors.New("OpenCode API request failed")
		e, _ := refuse(t, f, refusedStream(1793936224212, quota))
		if e.Kind != adapter.Limited {
			t.Fatalf("%+v", e)
		}
	})
	t.Run("free limit unchanged", func(t *testing.T) {
		f := newFake()
		f.usage = opencode.Usage{Go: idle}
		e, _ := refuse(t, f, refusedStream(1793936224212, freeError))
		if e.Kind != adapter.Limited {
			t.Fatalf("%+v", e)
		}
	})
}
