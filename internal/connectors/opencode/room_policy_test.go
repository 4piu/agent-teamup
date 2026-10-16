package opencode

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"strings"
	"sync"
	"testing"
	"time"
)

func testRoomPolicy(revision int64, text string) *connectorchat.RoomInstructions {
	p := &connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000000", Revision: revision, Text: text}
	if revision > 0 {
		role := "operator"
		now := time.Unix(10, 0).UTC()
		p.AuthorRole = &role
		p.UpdatedAt = &now
	}
	return p
}

type policyTestSource struct {
	mu      sync.Mutex
	current *connectorchat.RoomInstructions
	pending *connectorchat.PresentedRoomInstructions
	reads   int
}

func (s *policyTestSource) set(p *connectorchat.RoomInstructions, generation uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = p
	s.pending = &connectorchat.PresentedRoomInstructions{Instructions: p.Clone(), SessionGeneration: generation}
}
func (s *policyTestSource) CurrentRoomInstructions() *connectorchat.RoomInstructions {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil {
		return nil
	}
	p := s.current.Clone()
	return &p
}
func (s *policyTestSource) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending.Clone()
}
func (s *policyTestSource) ConsumePresentedRoomInstructions(shown *connectorchat.PresentedRoomInstructions) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if shown == nil || s.pending == nil || !s.pending.Instructions.Equal(shown.Instructions) || shown.SessionGeneration != s.pending.SessionGeneration {
		return false
	}
	s.pending = nil
	return true
}
func (s *policyTestSource) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return &connectorchat.PresentedRoomInstructions{Instructions: s.current.Clone(), SessionGeneration: 1}, nil
}

func TestRoomPolicyCacheRetainsWholeLatestClearAcrossReplacement(t *testing.T) {
	var cache roomPolicyPresentation
	first := &policyTestSource{}
	first.set(testRoomPolicy(1, "first"), 1)
	if err := cache.capture(first); err != nil {
		t.Fatal(err)
	}
	p := connectorchat.MailboxPresentation{MaxBytes: 256, EncodedSize: func(s string) (int, error) { return len(s), nil }}
	base := connectorchat.RenderedMailbox{Text: "base with cursor 123"}
	rendered, err := connectorchat.DecorateRoomInstructions(base, cache.pending, p)
	if err != nil || rendered.PresentedRoomInstructions != nil || cache.pending == nil || !strings.HasPrefix(rendered.Text, base.Text) {
		t.Fatalf("withheld: %+v %v", rendered, err)
	}
	// A retired borrow no longer exposes context; the owner still retains it.
	first.mu.Lock()
	first.current = nil
	first.pending = nil
	first.mu.Unlock()
	if err := cache.capture(first); err != nil || cache.pending.Instructions.Text != "first" {
		t.Fatal("retirement lost policy", err)
	}
	replacement := &policyTestSource{}
	replacement.set(testRoomPolicy(3, ""), 2)
	if err := cache.capture(replacement); err != nil {
		t.Fatal(err)
	}
	p.MaxBytes = 8192
	rendered, err = connectorchat.DecorateRoomInstructions(base, cache.pending, p)
	if err != nil || rendered.PresentedRoomInstructions == nil || !strings.Contains(rendered.Text, `"text":""`) {
		t.Fatalf("clear not shown: %+v %v", rendered, err)
	}
	old := rendered.PresentedRoomInstructions.Clone()
	replacement.set(testRoomPolicy(4, "newer"), 2)
	if err := cache.capture(replacement); err != nil {
		t.Fatal(err)
	}
	cache.consume(replacement, old)
	if cache.pending == nil || cache.pending.Instructions.Revision != 4 || replacement.PendingRoomInstructions() == nil {
		t.Fatal("older output consumed newer edit")
	}
	wrong := testRoomPolicy(5, "foreign")
	wrong.RoomID = "prj_00000000000000000000000004"
	replacement.set(wrong, 2)
	if err := cache.capture(replacement); err == nil {
		t.Fatal("cross-room policy accepted")
	}
}

func TestJoinRoomPolicyIncludesWholeGuidanceAndUninitializedWire(t *testing.T) {
	for _, revision := range []int64{0, 1, 2} {
		body := ""
		if revision == 1 {
			body = strings.Repeat("<&>\\\"é", 4000)
		}
		p := testRoomPolicy(revision, body)
		value := map[string]any{"outcome": "joined_ready"}
		if err := joinRoomPolicy(value, p); err != nil {
			t.Fatal(err)
		}
		if value["room_instructions"] != p {
			t.Fatal("join body replaced")
		}
		_, guidance := value["guidance"]
		if guidance != (revision > 0) {
			t.Fatalf("guidance at rev%d: %#v", revision, value)
		}
	}
	value := map[string]any{}
	if err := joinRoomPolicy(value, nil); err != nil || value["room_instructions"] != (*connectorchat.RoomInstructions)(nil) {
		t.Fatal("null join", value, err)
	}
}

func TestBridgePolicyOutputFailureAndEncodingAreNotSuccess(t *testing.T) {
	errWrite := errors.New("closed output")
	ctx := context.WithValue(context.Background(), roomPolicyOutputKey{}, func(any) error { return errWrite })
	if !errors.Is(presentBridgeOutput(ctx, "body"), errWrite) {
		t.Fatal("writer failure lost")
	}
	if err := presentBridgeOutput(context.Background(), func() {}); err == nil {
		t.Fatal("unencodable output accepted")
	}
}
