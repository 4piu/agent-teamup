package antigravity

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestWaitingOfferWithdrawal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		route  routeKind
		urgent bool
		take   string
	}{
		{name: "normal hooks offer", route: routeHooks},
		{name: "urgent hooks offer", route: routeHooks, urgent: true},
		{name: "taken by Stop", route: routeHooks, take: "Stop"},
		{name: "taken by PreInvocation", route: routeHooks, urgent: true, take: "PreInvocation"},
		{name: "tmux submission", route: routeTmux},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{}
			p := hooksPort(clock)
			if tc.route == routeTmux {
				p = tmuxPort(clock, &fakeTmux{})
			}
			withdrawer := localroom.Withdrawer(p)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := submitAsync(t, p, ctx, prompt(batchA), tc.urgent)
			switch tc.take {
			case "Stop":
				if got := p.HandleHook(req("Stop", stop(true))); !strings.Contains(got, `"decision":"continue"`) {
					t.Fatalf("Stop did not take the offer: %s", got)
				}
			case "PreInvocation":
				if got := p.HandleHook(req("PreInvocation", inv(1))); !strings.Contains(got, `"injectSteps"`) {
					t.Fatalf("PreInvocation did not take the urgent offer: %s", got)
				}
			}
			if withdrawer.Withdraw(batchB) {
				t.Fatal("withdraw accepted the wrong batch ID")
			}
			want := tc.route == routeHooks && tc.take == ""
			if got := withdrawer.Withdraw(batchA); got != want {
				t.Fatalf("Withdraw = %v, want %v", got, want)
			}
			if want {
				r := s.wait(t)
				if r.Outcome != localroom.DeliveryRefused || !errors.Is(r.Err, localroom.ErrWithdrawn) {
					t.Fatalf("withdrawn Submit = %+v", r)
				}
				if got := p.HandleHook(req("Stop", stop(true))); got != "{}" {
					t.Fatalf("Stop after withdrawal = %s", got)
				}
				if withdrawer.Withdraw(batchA) {
					t.Fatal("withdraw accepted an offer already finished")
				}
				return
			}
			receipt := req("PreInvocation", ids(batchA))
			if tc.take == "PreInvocation" {
				receipt = req("PostInvocation", ids(batchA))
			}
			if got := p.HandleHook(receipt); got != "{}" {
				t.Fatalf("receipt hook = %s", got)
			}
			if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
				t.Fatalf("untouched Submit = %+v", r)
			}
		})
	}
}

type offerReadContext struct{ context.Context }

func (offerReadContext) ReadBeforeOffer() bool { return true }

func TestHooksReadBeforeRegistrationLeavesNoOfferForStop(t *testing.T) {
	p := hooksPort(&fakeClock{})
	published := make(chan struct{})
	p.notice = func() { close(published) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan localroom.DeliveryResult, 1)
	go func() {
		result <- p.Submit(offerReadContext{ctx}, prompt(batchA), false)
	}()
	select {
	case <-published:
		t.Fatalf("registered a stale offer, Stop answered %s", p.HandleHook(req("Stop", stop(true))))
	case r := <-result:
		if r.Outcome != localroom.DeliveryRefused || !errors.Is(r.Err, localroom.ErrWithdrawn) {
			t.Fatalf("Submit = %+v, want withdrawal", r)
		}
	case <-time.After(time.Second):
		t.Fatal("Submit did not settle")
	}
	if got := p.HandleHook(req("Stop", stop(true))); got != "{}" {
		t.Fatalf("Stop after the early read = %s", got)
	}
}
