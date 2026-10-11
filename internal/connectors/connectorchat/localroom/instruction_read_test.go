package localroom

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestInstructionReadFollowsIntentAndConsumesNothing(t *testing.T) {
	const channel = "chn_00000000000000000000000000"
	requests := 0
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.Method != http.MethodGet || request.URL.Path != "/v1/channels/"+channel+"/instructions" || request.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Errorf("read = %s %s headers=%v", request.Method, request.URL.Path, request.Header)
		}
		want := connectorchat.IntentUse
		if requests == 2 {
			want = connectorchat.IntentPassive
		}
		if request.Header.Get(connectorchat.IntentHeader) != want {
			t.Errorf("intent = %v", request.Header)
		}
		return responseWith(http.StatusOK, `{"channel_id":"`+channel+`","revision":2,"text":"whole body"}`), nil
	})})
	room.pendingInstructions = []connectorchat.Instruction{{ChannelID: channel, Revision: 3, Text: "newer pending"}}
	for _, ctx := range []context.Context{context.Background(), connectorchat.Passive(context.Background())} {
		instruction, err := room.Instruction(ctx, channel)
		if err != nil || instruction.Revision != 2 || instruction.Text != "whole body" {
			t.Fatalf("instruction=%+v %v", instruction, err)
		}
	}
	if len(room.PendingInstructionUpdates()) != 1 {
		t.Fatal("a read consumed pending updates")
	}
	if _, err := room.Instruction(context.Background(), "bad"); err == nil || requests != 2 {
		t.Fatal("invalid channel caused I/O")
	}
}

func TestInstructionReadOnlyDefiniteNotFoundMeansRemoved(t *testing.T) {
	const channel = "chn_00000000000000000000000000"
	for _, test := range []struct {
		name    string
		status  int
		body    string
		missing bool
	}{
		{"missing", 404, `{"error":{"code":"not_found"}}`, true},
		{"forbidden", 403, `{"error":{"code":"forbidden"}}`, false},
		{"bad json", 200, `{`, false},
		{"wrong channel", 200, `{"channel_id":"chn_other","revision":2,"text":"wrong"}`, false},
		{"bad revision", 200, `{"channel_id":"` + channel + `","revision":0,"text":"wrong"}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return responseWith(test.status, test.body), nil })})
			instruction, err := room.Instruction(context.Background(), channel)
			if test.missing {
				if err != nil || instruction != nil {
					t.Fatalf("missing = %+v %v", instruction, err)
				}
			} else if err == nil {
				t.Fatalf("failure became removal: %+v", instruction)
			}
			if calls != 1 {
				t.Fatalf("definite result retried %d times", calls)
			}
		})
	}
	room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, context.Canceled })})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := room.Instruction(ctx, channel); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel = %v", err)
	}
}
