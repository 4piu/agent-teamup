package connectorchat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

type policyOneCallRoom struct {
	oneCallMailboxRoom
	pending *PresentedRoomInstructions
	closed  bool
}

func (r *policyOneCallRoom) Attachment() Attachment {
	return Attachment{MemberID: snapshotTestID("mem", 1)}
}
func (r *policyOneCallRoom) Connected() bool { return true }
func (r *policyOneCallRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	p := settings.Defaults()
	p.MaxToolResultBytes = 32768
	p.MaxMessageBytes = 1024
	p.LandMessageBytes = 512
	p.MaxMessageAttachments = 1
	return p, nil
}
func (r *policyOneCallRoom) PendingInstructionUpdates() []Instruction       { return nil }
func (r *policyOneCallRoom) ConsumePresentedInstructions([]Instruction) int { return 0 }
func (r *policyOneCallRoom) PendingRoomInstructions() *PresentedRoomInstructions {
	return r.pending.Clone()
}
func (r *policyOneCallRoom) ConsumePresentedRoomInstructions(shown *PresentedRoomInstructions) bool {
	if shown != nil && r.pending != nil && shown.Instructions.Equal(r.pending.Instructions) {
		r.pending = nil
		return true
	}
	return false
}
func (r *policyOneCallRoom) ReadRoomInstructions(context.Context) (*PresentedRoomInstructions, error) {
	return r.pending.Clone(), nil
}
func (r *policyOneCallRoom) Close(context.Context) error { r.closed = true; return nil }

type failedPolicyOutput struct{}

func (failedPolicyOutput) Write([]byte) (int, error) { return 0, errors.New("output lost") }

func TestOneCallRoomPolicyConsumesOnlySuccessfulWholeOutput(t *testing.T) {
	for _, success := range []bool{false, true} {
		r := &policyOneCallRoom{pending: &PresentedRoomInstructions{Instructions: sharedPolicy(1, "whole policy")}}
		var output io.Writer = failedPolicyOutput{}
		var buffer bytes.Buffer
		if success {
			output = &buffer
		}
		err := RunOneCall(context.Background(), strings.NewReader(`{}`), output, "status", func(context.Context) (ToolRoom, error) { return r, nil })
		if (err == nil) != success || (r.pending == nil) != success || !r.closed {
			t.Fatalf("success=%v err=%v pending=%v closed=%v", success, err, r.pending, r.closed)
		}
		if success && !strings.Contains(buffer.String(), "whole policy") {
			t.Fatal("policy omitted")
		}
	}
}
func TestOneCallRoomPolicyExplicitReadStaysWhole(t *testing.T) {
	text := strings.Repeat("<&>", 21000)
	r := &policyOneCallRoom{pending: &PresentedRoomInstructions{Instructions: sharedPolicy(3, text)}}
	var output bytes.Buffer
	if err := RunOneCall(context.Background(), strings.NewReader(`{"room":true}`), &output, "read_instructions", func(context.Context) (ToolRoom, error) { return r, nil }); err != nil {
		t.Fatal(err)
	}
	if r.pending != nil || !strings.Contains(output.String(), text) || !strings.Contains(output.String(), "oversized result") {
		t.Fatal("explicit whole policy lost/left pending")
	}
}
