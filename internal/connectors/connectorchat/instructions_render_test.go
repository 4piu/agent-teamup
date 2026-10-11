package connectorchat

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func decodeInstructionsResult(t *testing.T, result RenderedMailbox) modelInstructions {
	t.Helper()
	text := result.Text
	if result.Oversized {
		_, text, _ = strings.Cut(text, "\n")
	}
	var page modelInstructions
	if err := json.Unmarshal([]byte(text), &page); err != nil {
		t.Fatalf("instructions = %s, %v", text, err)
	}
	return page
}

func TestRenderInstructionsPagesWholeBodiesWithoutSkippingWithheldChannels(t *testing.T) {
	instructions := []Instruction{}
	for n := 8; n > 0; n-- {
		instructions = append(instructions, Instruction{ChannelID: snapshotTestID("chn", n), Revision: int64(n), Text: strings.Repeat("<>&\"\x00", 200)})
	}
	original := append([]Instruction(nil), instructions...)
	p := renderTestPresentation()
	p.MaxBytes = 8192
	query := ReadInstructionsRequest{}
	seen := []string{}
	pages := 0
	for {
		result, err := RenderInstructionsPage(instructions, query, p)
		if err != nil || result.Oversized || result.EncodedBytes > p.MaxBytes {
			t.Fatalf("page = %+v, %v", result, err)
		}
		page := decodeInstructionsResult(t, result)
		if len(page.Instructions) == 0 || len(result.PresentedInstructions) != len(page.Instructions) {
			t.Fatalf("missing body metadata: %+v", result)
		}
		for _, value := range page.Instructions {
			if value.Text == nil || *value.Text != instructions[0].Text || value.FullBytes != len(instructions[0].Text) {
				t.Fatalf("body was cut: %+v", value)
			}
			seen = append(seen, value.ChannelID)
		}
		pages++
		if !page.HasMore {
			if result.InstructionsContinuation != nil {
				t.Fatal("final page has a cursor")
			}
			break
		}
		if page.Continuation == nil || page.Continuation.AfterChannelID != seen[len(seen)-1] || !reflect.DeepEqual(page.Continuation, result.InstructionsContinuation) {
			t.Fatalf("cursor skips withheld items: %+v", page)
		}
		query = *page.Continuation
		if pages > len(instructions) {
			t.Fatal("cursor did not progress")
		}
	}
	want := []string{}
	for n := 1; n <= 8; n++ {
		want = append(want, snapshotTestID("chn", n))
	}
	if pages < 3 || !reflect.DeepEqual(seen, want) || !reflect.DeepEqual(instructions, original) {
		t.Fatalf("pages=%d seen=%v input mutated=%v", pages, seen, !reflect.DeepEqual(instructions, original))
	}
}

func TestRenderInstructionsComparesReturnedRevisionWithoutRelabelling(t *testing.T) {
	channel := snapshotTestID("chn", 1)
	expected := int64(4)
	for _, test := range []struct {
		name, state string
		revision    int64
		missing     bool
		presented   int
	}{
		{"same", "current", 4, false, 1}, {"newer", "changed", 5, false, 1}, {"older", "older", 3, false, 0}, {"removed", "removed", 0, true, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := []Instruction{{ChannelID: channel, Revision: test.revision, Text: "whole instructions"}}
			if test.missing {
				input = nil
			}
			result, err := RenderInstructionsPage(input, ReadInstructionsRequest{ChannelID: channel, Revision: &expected}, renderTestPresentation())
			if err != nil {
				t.Fatal(err)
			}
			page := decodeInstructionsResult(t, result)
			value := page.Instructions[0]
			if page.HasMore || value.State != test.state || value.ExpectedRevision == nil || *value.ExpectedRevision != expected || len(result.PresentedInstructions) != test.presented {
				t.Fatalf("page = %+v, result=%+v", page, result)
			}
			if test.missing {
				if value.Revision != nil || value.Text != nil {
					t.Fatal("invented a removed revision/body")
				}
			} else if value.Revision == nil || *value.Revision != test.revision || value.Text == nil || *value.Text != input[0].Text {
				t.Fatal("relabelled or lost body")
			}
		})
	}
}

func TestRenderInstructionsOversizedSingleItemStaysWhole(t *testing.T) {
	channel := snapshotTestID("chn", 1)
	instruction := Instruction{ChannelID: channel, Revision: 2, Text: strings.Repeat("\"\x00<>", 2000)}
	p := renderTestPresentation()
	p.MaxBytes = 8192
	result, err := RenderInstructionsPage([]Instruction{instruction, {ChannelID: snapshotTestID("chn", 2), Revision: 1, Text: "next"}}, ReadInstructionsRequest{}, p)
	if err != nil || !result.Oversized || !result.HasMore || len(result.PresentedInstructions) != 1 {
		t.Fatalf("result = %+v, %v", result, err)
	}
	page := decodeInstructionsResult(t, result)
	if len(page.Instructions) != 1 || *page.Instructions[0].Text != instruction.Text || page.Continuation.AfterChannelID != channel {
		t.Fatalf("whole-item path lost data: %+v", page)
	}
	measured, _ := p.EncodedSize(result.Text)
	if result.EncodedBytes != measured {
		t.Fatal("marker/frame were not measured")
	}
}

type instructionToolRoom struct {
	snapshot                    map[string]any
	instruction                 *Instruction
	snapshotErr, instructionErr error
	reads, instructionReads     int
}

func (r *instructionToolRoom) Snapshot(context.Context) (map[string]any, error) {
	r.reads++
	return r.snapshot, r.snapshotErr
}
func (r *instructionToolRoom) Instruction(context.Context, string) (*Instruction, error) {
	r.instructionReads++
	return r.instruction, r.instructionErr
}

func TestMailboxInstructionToolUsesCurrentAssignmentAndRevisionCheckedGET(t *testing.T) {
	channel := snapshotTestID("chn", 1)
	r := &instructionToolRoom{snapshot: snapshotTestDocument(), instruction: &Instruction{ChannelID: channel, Revision: 6, Text: "GET body, newer than snapshot"}}
	p := renderTestPresentation()
	p.SelfMemberID = snapshotTestID("mem", 1)
	result, err := ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{"channel_id":"`+channel+`","revision":4}`), p)
	if err != nil || r.reads != 1 || r.instructionReads != 1 {
		t.Fatalf("result=%+v err=%v reads=%d/%d", result, err, r.reads, r.instructionReads)
	}
	page := decodeInstructionsResult(t, result)
	if page.Instructions[0].State != "changed" || *page.Instructions[0].Revision != 6 || result.PresentedInstructions[0].Text != r.instruction.Text {
		t.Fatalf("read relabelled: %+v", result)
	}
	// A list uses the coherent snapshot, not a series of differently timed GETs.
	result, err = ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{}`), p)
	if err != nil || r.instructionReads != 1 || result.PresentedInstructions[0].Revision != 4 {
		t.Fatalf("list=%+v %v", result, err)
	}
	// Not assigned: no cross-channel GET, and an explicit removal without a
	// fictitious revision or a consumption claim.
	result, err = ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{"channel_id":"`+snapshotTestID("chn", 2)+`","revision":4}`), p)
	if err != nil || r.instructionReads != 1 || decodeInstructionsResult(t, result).Instructions[0].State != "not_assigned" || len(result.PresentedInstructions) != 0 {
		t.Fatalf("unassigned=%+v %v", result, err)
	}
	r.instruction = nil
	result, err = ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{"channel_id":"`+channel+`"}`), p)
	if err != nil || decodeInstructionsResult(t, result).Instructions[0].State != "removed" {
		t.Fatalf("404=%+v %v", result, err)
	}
	failure := errors.New("failed GET")
	r.instructionErr = failure
	if result, err = ExecuteMailboxInstructionsTool(context.Background(), r, []byte(`{"channel_id":"`+channel+`"}`), p); !errors.Is(err, failure) || len(result.PresentedInstructions) != 0 {
		t.Fatalf("failure consumed: %+v %v", result, err)
	}
}

func TestMailboxInstructionToolRejectsInvalidInputBeforeIO(t *testing.T) {
	r := &instructionToolRoom{}
	p := renderTestPresentation()
	p.SelfMemberID = snapshotTestID("mem", 1)
	channel := snapshotTestID("chn", 1)
	for _, raw := range []string{``, `[]`, `{"revision":1}`, `{"channel_id":"short"}`, `{"channel_id":"` + channel + `","after_channel_id":"` + channel + `"}`, `{"channel_id":"` + channel + `","revision":0}`, `{"after_channel_id":"bad"}`, `{"unknown":true}`} {
		if _, err := ExecuteMailboxInstructionsTool(context.Background(), r, []byte(raw), p); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if r.reads != 0 || r.instructionReads != 0 {
		t.Fatal("invalid input did I/O")
	}
	for _, invalid := range [][]Instruction{{{ChannelID: channel, Revision: 0}}, {{ChannelID: channel, Revision: 1, Removed: true}}, {{ChannelID: channel, Revision: 1}, {ChannelID: channel, Revision: 1}}} {
		if _, err := RenderInstructionsPage(invalid, ReadInstructionsRequest{}, p); err == nil {
			t.Fatalf("accepted invalid source %+v", invalid)
		}
	}
	failure := errors.New("output encoding failed")
	p.EncodedSize = func(string) (int, error) { return 0, failure }
	result, err := RenderInstructionsPage([]Instruction{{ChannelID: channel, Revision: 1, Text: "pending"}}, ReadInstructionsRequest{}, p)
	if !errors.Is(err, failure) || len(result.PresentedInstructions) != 0 {
		t.Fatalf("failed encoding claimed presentation: %+v %v", result, err)
	}
}
