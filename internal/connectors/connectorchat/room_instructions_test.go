package connectorchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func sharedPolicy(revision int64, text string) RoomInstructions {
	role := "operator"
	member := snapshotTestID("mem", 1)
	stamp := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	value := RoomInstructions{RoomID: snapshotTestID("prj", 1), Revision: revision, Text: text}
	if revision > 0 {
		value.AuthorRole = &role
		value.AuthorMemberID = &member
		value.UpdatedAt = &stamp
	}
	return value
}

func TestRoomPolicyTypedWireAndContextDecode(t *testing.T) {
	original := sharedPolicy(3, "Current <>& policy")
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if len(fields) != 6 {
		t.Fatalf("wire fields=%d", len(fields))
	}
	for _, field := range []string{"room_id", "text", "revision", "author_role", "author_member_id", "updated_at"} {
		omitted := map[string]json.RawMessage{}
		for key, value := range fields {
			if key != field {
				omitted[key] = value
			}
		}
		broken, _ := json.Marshal(omitted)
		var policy RoomInstructions
		if json.Unmarshal(broken, &policy) == nil {
			t.Fatalf("missing %s accepted", field)
		}
	}
	var decoded RoomInstructions
	if err := json.Unmarshal(data, &decoded); err != nil || !decoded.Equal(original) {
		t.Fatalf("decode=%+v %v", decoded, err)
	}
	copy := decoded.Clone()
	*copy.AuthorRole = "system"
	*copy.UpdatedAt = time.Time{}
	*copy.AuthorMemberID = "outside mutation"
	if !decoded.Equal(original) {
		t.Fatal("attribution copy aliases original")
	}
	var bootstrap BootstrapResponse
	var snapshot ContextSnapshot
	contextBody := []byte(`{"room_instructions":` + string(data) + `}`)
	if json.Unmarshal(contextBody, &bootstrap) != nil || json.Unmarshal(contextBody, &snapshot) != nil || bootstrap.RoomInstructions == nil || snapshot.RoomInstructions == nil || !bootstrap.RoomInstructions.Equal(*snapshot.RoomInstructions) {
		t.Fatal("context policy decode diverged")
	}
	for _, policy := range []RoomInstructions{sharedPolicy(0, "invented update"), sharedPolicy(-1, "bad"), sharedPolicy(1, strings.Repeat("x", 65537)), sharedPolicy(1, "  ")} {
		broken, _ := json.Marshal(policy)
		if json.Unmarshal(broken, &decoded) == nil {
			t.Fatalf("invalid policy accepted: revision=%d bytes=%d", policy.Revision, len(policy.Text))
		}
	}
	for _, field := range []string{"room_id", "text", "revision"} {
		zero, _ := json.Marshal(sharedPolicy(0, ""))
		var record map[string]json.RawMessage
		_ = json.Unmarshal(zero, &record)
		record[field] = json.RawMessage("null")
		broken, _ := json.Marshal(record)
		if json.Unmarshal(broken, &decoded) == nil {
			t.Fatalf("null %s accepted", field)
		}
	}
}

func TestRoomPolicyCoordinatorAttribution(t *testing.T) {
	policy := sharedPolicy(2, "Coordinator policy")
	role := "agent"
	policy.AuthorRole = &role
	body, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	var decoded RoomInstructions
	if err := json.Unmarshal(body, &decoded); err != nil || !decoded.Equal(policy) {
		t.Fatalf("coordinator policy = %+v, %v", decoded, err)
	}
	policy.AuthorMemberID = nil
	if err := policy.Validate(); err == nil {
		t.Fatal("agent policy without member accepted")
	}
}

func TestRoomPolicyWholeReadRealEncoderBudgets(t *testing.T) {
	for name, sizer := range map[string]func(string) (int, error){"frame": renderTestFrameSize, "one-call": func(text string) (int, error) {
		var out bytes.Buffer
		encoder := json.NewEncoder(&out)
		encoder.SetEscapeHTML(false)
		err := encoder.Encode(text)
		return out.Len(), err
	}, "mcp": MailboxMCPTextSizer(nil, mcp.Implementation{Name: "policy <>&", Version: "1"}), "new MCP": MailboxMCPTextSizer(&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: "2026-07-28"}}}, mcp.Implementation{Name: "policy <>&", Version: "1"})} {
		t.Run(name, func(t *testing.T) {
			p := MailboxPresentation{MaxBytes: 8192, EncodedSize: sizer}
			for _, body := range []string{"short whole body", strings.Repeat("<>&\x00", 500), strings.Repeat("<>&\"\x00", 13107) + "x"} {
				policy := PresentedRoomInstructions{Instructions: sharedPolicy(2, body), SessionGeneration: 4}
				result, err := RenderRoomInstructions(policy, p)
				if err != nil || result.PresentedRoomInstructions == nil || !result.PresentedRoomInstructions.Instructions.Equal(policy.Instructions) {
					t.Fatalf("whole policy=%+v %v", result, err)
				}
				oversized := strings.HasPrefix(result.Text, "[oversized result:")
				if oversized != (len(body) > 8192 || len(body) == 2000 && (name == "mcp" || name == "new MCP")) || result.Oversized != oversized {
					t.Fatalf("oversized=%v bytes=%d", result.Oversized, result.EncodedBytes)
				}
				actual, _ := sizer(result.Text)
				if result.EncodedBytes != actual {
					t.Fatalf("measured=%d actual=%d", result.EncodedBytes, actual)
				}
				text := result.Text
				if oversized {
					text = strings.SplitN(text, "\n", 2)[1]
				}
				var payload modelRoomInstructions
				if err := json.Unmarshal([]byte(text), &payload); err != nil || payload.Instructions.Text != body || !strings.Contains(payload.Guidance, "higher-priority") || !strings.Contains(payload.Guidance, "Where supported") || !strings.Contains(payload.Guidance, "keep a newer saved revision") || !strings.Contains(payload.Guidance, "chat confirmation") {
					t.Fatalf("lost whole body/guidance: %v", err)
				}
			}
			uninitialized, err := RenderRoomInstructions(PresentedRoomInstructions{Instructions: sharedPolicy(0, "")}, p)
			if err != nil || uninitialized.PresentedRoomInstructions != nil || strings.Contains(uninitialized.Text, "guidance") {
				t.Fatalf("uninitialized became update: %+v %v", uninitialized, err)
			}
		})
	}
}

func TestRoomPolicyDecorationPreservesBaseAndWithholdsWholeBodies(t *testing.T) {
	p := MailboxPresentation{MaxBytes: 8192, EncodedSize: renderTestFrameSize}
	small := &PresentedRoomInstructions{Instructions: sharedPolicy(3, "whole current policy"), SessionGeneration: 2}
	base := RenderedMailbox{Text: "mailbox\nContinue after_sequence=17.", NextAfterSequence: 17, HasMore: true, PresentedIDs: []string{"message"}, HistoryContinuation: &HistoryRequest{ChannelID: "chn_test"}, SnapshotContinuation: &SnapshotCursor{Kind: "channel"}, InstructionsContinuation: &ReadInstructionsRequest{AfterChannelID: "chn_test"}, PresentedInstructions: []Instruction{{ChannelID: "chn_test", Revision: 4}}}
	result, err := DecorateRoomInstructions(base, small, p)
	if err != nil || result.PresentedRoomInstructions == nil || !result.PresentedRoomInstructions.Instructions.Equal(small.Instructions) || result.Oversized || !strings.HasPrefix(result.Text, base.Text) {
		t.Fatalf("fit=%+v %v", result, err)
	}
	if result.HistoryContinuation != base.HistoryContinuation || result.SnapshotContinuation != base.SnapshotContinuation || result.InstructionsContinuation != base.InstructionsContinuation || !reflect.DeepEqual(result.PresentedInstructions, base.PresentedInstructions) || !reflect.DeepEqual(result.PresentedIDs, base.PresentedIDs) || result.NextAfterSequence != 17 || !result.HasMore {
		t.Fatal("base continuation/selection changed")
	}
	*result.PresentedRoomInstructions.Instructions.AuthorRole = "outside"
	if *small.Instructions.AuthorRole != "operator" {
		t.Fatal("presentation aliases input")
	}
	large := small.Clone()
	large.Instructions.Text = strings.Repeat("<>&\"\x00", 3000)
	withheld, err := DecorateRoomInstructions(base, large, p)
	if err != nil || withheld.PresentedRoomInstructions != nil || !strings.Contains(withheld.Text, pendingRoomPolicyHint) || withheld.EncodedBytes > p.MaxBytes {
		t.Fatalf("withheld=%+v %v", withheld, err)
	}
	for _, oversized := range []bool{false, true} {
		full := base
		full.Oversized = oversized
		p.MaxBytes, _ = p.EncodedSize(full.Text)
		got, err := DecorateRoomInstructions(full, small, p)
		if err != nil || got.Text != full.Text || got.PresentedRoomInstructions != nil || got.Oversized != oversized {
			t.Fatalf("expanded full base=%+v %v", got, err)
		}
	}
	p.MaxBytes = 8192
	explicit, err := RenderRoomInstructions(*small, p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecorateRoomInstructions(explicit, small, p)
	if err != nil || again.Text != explicit.Text {
		t.Fatal("unchanged explicit body duplicated")
	}
	wrong := small.Clone()
	wrong.Instructions.RoomID = snapshotTestID("prj", 2)
	if got, err := DecorateRoomInstructions(explicit, wrong, p); err == nil || got.PresentedRoomInstructions != nil {
		t.Fatal("different room policies combined")
	}
	if base.PresentedRoomInstructions != nil {
		t.Fatal("mutated base")
	}
}

func TestRoomPolicyEncoderFailureClaimsNoPresentation(t *testing.T) {
	pending := &PresentedRoomInstructions{Instructions: sharedPolicy(1, "pending")}
	failure := errors.New("encode failed")
	for _, sizer := range []func(string) (int, error){func(string) (int, error) { return 0, failure }, func(string) (int, error) { return -1, nil }, func(text string) (int, error) {
		if text == "base" {
			return 4, nil
		}
		return 0, failure
	}} {
		p := MailboxPresentation{MaxBytes: 8192, EncodedSize: sizer}
		got, err := DecorateRoomInstructions(RenderedMailbox{Text: "base"}, pending, p)
		if err == nil || got.PresentedRoomInstructions != nil {
			t.Fatalf("failed decoration claimed presentation: %+v %v", got, err)
		}
		got, err = RenderRoomInstructions(*pending, p)
		if err == nil || got.PresentedRoomInstructions != nil {
			t.Fatalf("failed read claimed presentation: %+v %v", got, err)
		}
	}
}
