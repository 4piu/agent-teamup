package connectorchat

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestDecorateInstructionsFitsWholeUpdatesAndPreservesBaseContinuations(t *testing.T) {
	p := renderTestPresentation()
	p.MaxBytes = 8192
	large := Instruction{ChannelID: snapshotTestID("chn", 1), Revision: 2, Text: strings.Repeat("\"\x00", 9000)}
	small := Instruction{ChannelID: snapshotTestID("chn", 2), Revision: 3, Text: "Follow <>& and these quotes: \"a\"."}
	removed := Instruction{ChannelID: snapshotTestID("chn", 3), Revision: 8, Removed: true}
	base := RenderedMailbox{Text: "original mailbox text\nContinue after_sequence=7.", HasMore: true, NextAfterSequence: 7, PresentedIDs: []string{"message"}, SnapshotContinuation: &SnapshotCursor{Kind: "channel", AfterID: large.ChannelID}, HistoryContinuation: &HistoryRequest{ChannelID: small.ChannelID}}
	pending := []Instruction{removed, large, small}
	result, err := DecorateMailboxInstructions(base, pending, p)
	if err != nil || result.Oversized || result.EncodedBytes > p.MaxBytes || !strings.HasPrefix(result.Text, base.Text) {
		t.Fatalf("bytes=%d oversized=%v prefix=%v error=%v", result.EncodedBytes, result.Oversized, strings.HasPrefix(result.Text, base.Text), err)
	}
	if !strings.Contains(result.Text, small.Text[:6]) || !strings.Contains(result.Text, `"state":"removed"`) || !strings.Contains(result.Text, pendingInstructionsHint) || strings.Contains(result.Text, large.Text) {
		t.Fatalf("missing fitting body/removal or exposed large body: %s", result.Text)
	}
	if !reflect.DeepEqual(result.PresentedInstructions, []Instruction{small, removed}) || !reflect.DeepEqual(result.PresentedIDs, base.PresentedIDs) || result.HistoryContinuation != base.HistoryContinuation || result.SnapshotContinuation != base.SnapshotContinuation || result.NextAfterSequence != 7 || !result.HasMore {
		t.Fatalf("lost selection metadata: %+v", result)
	}
	if !reflect.DeepEqual(pending, []Instruction{removed, large, small}) || len(base.PresentedInstructions) != 0 {
		t.Fatal("decoration mutated inputs")
	}
	actual, _ := p.EncodedSize(result.Text)
	if actual != result.EncodedBytes {
		t.Fatal("did not measure final frame/hint")
	}
}

func TestDecorateInstructionsCannotExpandFullOrOversizedBase(t *testing.T) {
	update := Instruction{ChannelID: snapshotTestID("chn", 1), Revision: 1, Text: "pending"}
	for _, oversized := range []bool{false, true} {
		p := renderTestPresentation()
		base := RenderedMailbox{Text: "exactly full", Oversized: oversized}
		p.MaxBytes, _ = p.EncodedSize(base.Text)
		result, err := DecorateMailboxInstructions(base, []Instruction{update}, p)
		if err != nil || result.Text != base.Text || len(result.PresentedInstructions) != 0 || result.Oversized != oversized {
			t.Fatalf("base expanded = %+v, %v", result, err)
		}
	}
}

func TestDecorateInstructionsDoesNotDuplicateOrRegressAnExplicitRead(t *testing.T) {
	p := renderTestPresentation()
	current := Instruction{ChannelID: snapshotTestID("chn", 1), Revision: 4, Text: "already presented"}
	base := RenderedMailbox{Text: "explicit read", PresentedInstructions: []Instruction{current}}
	for _, pending := range []Instruction{current, {ChannelID: current.ChannelID, Revision: 3, Removed: true}} {
		result, err := DecorateMailboxInstructions(base, []Instruction{pending}, p)
		if err != nil || result.Text != base.Text || !reflect.DeepEqual(result.PresentedInstructions, base.PresentedInstructions) {
			t.Fatalf("regressed/duplicated: %+v %v", result, err)
		}
	}
	newer := Instruction{ChannelID: current.ChannelID, Revision: 5, Text: "new arrival"}
	result, err := DecorateMailboxInstructions(base, []Instruction{newer}, p)
	if err != nil || len(result.PresentedInstructions) != 2 || !strings.Contains(result.Text, newer.Text) || len(base.PresentedInstructions) != 1 {
		t.Fatalf("lost newer arrival/aliased base: %+v %v", result, err)
	}
}

func TestDecorateInstructionsFailureClaimsNoPresentation(t *testing.T) {
	p := renderTestPresentation()
	update := Instruction{ChannelID: snapshotTestID("chn", 1), Revision: 1, Text: "pending"}
	failure := errors.New("frame encoding failed")
	p.EncodedSize = func(text string) (int, error) {
		if text == "base" {
			return 4, nil
		}
		return 0, failure
	}
	result, err := DecorateMailboxInstructions(RenderedMailbox{Text: "base"}, []Instruction{update}, p)
	if !errors.Is(err, failure) || len(result.PresentedInstructions) != 0 {
		t.Fatalf("failure claimed output: %+v %v", result, err)
	}
	p = renderTestPresentation()
	for _, updates := range [][]Instruction{{{ChannelID: "bad", Revision: 1}}, {update, update}} {
		if _, err := DecorateMailboxInstructions(RenderedMailbox{Text: "base"}, updates, p); err == nil {
			t.Fatal("accepted invalid coalesced state")
		}
	}
}
