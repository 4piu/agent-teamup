package antigravity

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestWaitingOfferWithdrawal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		route  routeKind
		urgent bool
		take   bool
	}{
		{name: "normal hooks offer", route: routeHooks},
		{name: "urgent hooks offer", route: routeHooks, urgent: true},
		{name: "taken by Stop", route: routeHooks, take: true},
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
			if tc.take && !strings.Contains(p.HandleHook(req("Stop", stop(true))), `"decision":"continue"`) {
				t.Fatal("Stop did not take the offer")
			}
			if withdrawer.Withdraw(batchB) {
				t.Fatal("withdraw accepted the wrong batch ID")
			}
			want := tc.route == routeHooks && !tc.take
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
			if got := p.HandleHook(req("PreInvocation", ids(batchA))); got != "{}" {
				t.Fatalf("untouched route's PreInvocation = %s", got)
			}
			if r := s.wait(t); r.Outcome != localroom.DeliveryAccepted {
				t.Fatalf("untouched Submit = %+v", r)
			}
		})
	}
}
