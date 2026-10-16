package opencode

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"testing"
)

type policyHintSignalFixture struct {
	values []*connectorchat.PresentedRoomInstructions
	last   int64
}

func (f *policyHintSignalFixture) WaitRoomInstructionsChange(ctx context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	if len(f.values) == 0 {
		return nil, context.Canceled
	}
	v := f.values[0]
	f.values = f.values[1:]
	f.last = v.Instructions.Revision
	return v, nil
}
func (f *policyHintSignalFixture) IsCurrentRoomInstructions(v *connectorchat.PresentedRoomInstructions) bool {
	return v.Instructions.Revision != 2 && v.Instructions.Revision != 3
}
func TestRoomPolicyHintsCoalesceSessionAndSkipBusyOfflineStale(t *testing.T) {
	f := &policyHintSignalFixture{}
	for _, entry := range []struct {
		revision   int64
		generation uint64
	}{{1, 1}, {1, 1}, {2, 1}, {3, 1}, {4, 1}, {5, 1}, {5, 1}, {5, 2}} {
		body := "private room policy"
		if entry.revision == 5 {
			body = ""
		}
		f.values = append(f.values, &connectorchat.PresentedRoomInstructions{Instructions: testRoomPolicy(entry.revision, body).Clone(), SessionGeneration: entry.generation})
	}
	var prompts []string
	runRoomPolicyHints(context.Background(), f, func() bool { return f.last != 4 }, func(prompt string) { prompts = append(prompts, prompt) })
	if len(prompts) != 3 {
		t.Fatalf("hint count=%d, want rev1/rev5/rev5 new session", len(prompts))
	}
	for _, prompt := range prompts {
		if prompt != roomPolicyHint {
			t.Fatalf("policy body in hint: %q", prompt)
		}
	}
}
