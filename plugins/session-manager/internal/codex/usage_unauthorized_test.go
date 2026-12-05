package codex

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

// The message is the one recorded 2026-11-19 in the host's stderr.
const usage401 = "failed to fetch codex rate limits: GET https://chatgpt.com/backend-api/wham/usage failed: 401 Unauthorized; content-type=application/json; body={\"error\":{\"code\":\"token_revoked\"}}"

const usageSignedOut = "codex account authentication required to read rate limits"

func TestUsageReadUnauthorizedPredicate(t *testing.T) {
	// SO-1 (U-1): -32600 with the recorded message is a sign-in refusal; another -32600 message, or the message under another code, is not.
	for _, c := range []struct {
		code int
		msg  string
		want bool
	}{
		{-32600, usageSignedOut, true},
		{-32600, "invalid request", false},
		{-32600, "codex account authentication required for this request", true},
		{-32600, "upstream: " + usageSignedOut, false},
		{-32603, usageSignedOut, false},
	} {
		if got := UsageReadUnauthorized(&ControllerError{Kind: ErrorRPC, Method: "account/rateLimits/read", Message: c.msg, Code: c.code}); got != c.want {
			t.Errorf("%d %q: %v", c.code, c.msg, got)
		}
	}
	for message, want := range map[string]bool{
		usage401: true,
		"failed to fetch codex rate limits: GET https://chatgpt.com/backend-api/wham/usage failed: 500 Internal Server Error": false,
		"codex account authentication required": false,
	} {
		if got := UsageReadUnauthorized(&ControllerError{Kind: ErrorRPC, Method: "account/rateLimits/read", Message: message, Code: -32603}); got != want {
			t.Errorf("%q: %v", message, got)
		}
	}
	if UsageReadUnauthorized(context.DeadlineExceeded) || UsageReadUnauthorized(nil) {
		t.Error("a timeout or no error is not a sign-in failure")
	}
}

// U-5 (TF-6): the poller reports a 401 usage read once, and a timeout not at all.
func TestUsagePollerReportsSignInRefusalOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reported []error
		p := &usageTransport{incoming: make(chan []byte, 16), sent: make(chan map[string]json.RawMessage, 16), closed: make(chan struct{})}
		c := newController(p, "", time.Second, true)
		c.usage = func([]RuntimeLimitWindow) { t.Error("a refused read published windows") }
		c.usageUnauthorized = func(err error) { reported = append(reported, err) }
		go c.readLoop()
		t.Cleanup(func() { c.Close(context.Background()); c.usagePoll.Wait() })
		initialized := make(chan error, 1)
		go func() { initialized <- c.initialize(context.Background()) }()
		p.answer(p.next(t, "initialize"), `{"userAgent":"codex/0.165.0","platformOs":"`+hostPlatformOS()+`","codexHome":"/home/test/.codex"}`)
		p.next(t, "initialized")
		if err := <-initialized; err != nil {
			t.Fatal(err)
		}
		// A read nobody answers times out: nothing is reported.
		p.next(t, "account/rateLimits/read")
		time.Sleep(usagepoll.Timeout + time.Second)
		synctest.Wait()
		if len(reported) != 0 {
			t.Fatal("a timeout was reported", reported)
		}
		for i := 0; i < 2; i++ {
			c.usagePoll.Trigger()
			synctest.Wait()
			id := p.next(t, "account/rateLimits/read")
			msg, _ := json.Marshal(usage401)
			p.incoming <- []byte(`{"id":` + string(id) + `,"error":{"code":-32603,"message":` + string(msg) + `}}`)
			synctest.Wait()
		}
		if len(reported) != 1 || !UsageReadUnauthorized(reported[0]) {
			t.Fatal(reported)
		}
	})
}

// U-1 (SO-1): the poller reports a -32600 sign-in refusal once, publishes no windows, and ignores another -32600 message.
func TestUsagePollerReportsSignedOutRefusalOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reported []error
		p := &usageTransport{incoming: make(chan []byte, 16), sent: make(chan map[string]json.RawMessage, 16), closed: make(chan struct{})}
		c := newController(p, "", time.Second, true)
		c.usage = func([]RuntimeLimitWindow) { t.Error("a refused read published windows") }
		c.usageUnauthorized = func(err error) { reported = append(reported, err) }
		go c.readLoop()
		t.Cleanup(func() { c.Close(context.Background()); c.usagePoll.Wait() })
		initialized := make(chan error, 1)
		go func() { initialized <- c.initialize(context.Background()) }()
		p.answer(p.next(t, "initialize"), `{"userAgent":"codex/0.165.0","platformOs":"`+hostPlatformOS()+`","codexHome":"/home/test/.codex"}`)
		p.next(t, "initialized")
		if err := <-initialized; err != nil {
			t.Fatal(err)
		}
		// A read nobody answers times out: nothing is reported.
		p.next(t, "account/rateLimits/read")
		time.Sleep(usagepoll.Timeout + time.Second)
		synctest.Wait()
		if len(reported) != 0 {
			t.Fatal("a timeout was reported", reported)
		}
		answer := func(message string) {
			c.usagePoll.Trigger()
			synctest.Wait()
			id := p.next(t, "account/rateLimits/read")
			msg, _ := json.Marshal(message)
			p.incoming <- []byte(`{"id":` + string(id) + `,"error":{"code":-32600,"message":` + string(msg) + `}}`)
			synctest.Wait()
		}
		answer("invalid request")
		if len(reported) != 0 {
			t.Fatal("another -32600 message was reported", reported)
		}
		answer(usageSignedOut)
		answer(usageSignedOut)
		if len(reported) != 1 || !UsageReadUnauthorized(reported[0]) {
			t.Fatal(reported)
		}
	})
}
