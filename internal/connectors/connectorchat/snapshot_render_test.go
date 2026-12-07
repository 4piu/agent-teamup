package connectorchat

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
)

func snapshotTestID(kind string, number int) string {
	raw := make([]byte, 16)
	binary.BigEndian.PutUint64(raw[8:], uint64(number))
	id, err := identity.GenerateFrom(kind, bytes.NewReader(raw))
	if err != nil {
		panic(err)
	}
	return id
}

func snapshotTestDocument() map[string]any {
	m1, m2 := snapshotTestID("mem", 1), snapshotTestID("mem", 2)
	c1, c2 := snapshotTestID("chn", 1), snapshotTestID("chn", 2)
	return map[string]any{
		"through_sequence": 10,
		"members": []any{
			map[string]any{"id": m2, "display_name": "Other", "presence": "online", "activity": map[string]any{"status": "busy", "historical": false}, "channels": []string{"must not duplicate cohorts"}},
			map[string]any{"id": m1, "display_name": "Me", "presence": "offline", "activity": map[string]any{"status": "idle", "historical": true}, "mail_paused": true, "worker": map[string]any{"state": "running", "sub_state": "idle", "host_id": "svc_test", "reported_at": "2026-10-29T14:00:00Z"}},
		},
		"channels": []any{
			map[string]any{"id": c2, "name": "second", "description": "description two", "status": "archived"},
			map[string]any{"id": c1, "name": "first", "description": "description one", "status": "active"},
		},
		"cohorts": []any{
			map[string]any{"channel_id": c1, "member_ids": []string{m2, m1}},
			map[string]any{"channel_id": c2, "member_ids": []string{}},
		},
		"instructions": []Instruction{{ChannelID: c1, Revision: 4, Text: "INSTRUCTION_BODY_NOT_IN_SNAPSHOT"}},
	}
}

func decodeSnapshotResult(t *testing.T, result RenderedMailbox) modelSnapshot {
	t.Helper()
	text := result.Text
	if result.Oversized {
		_, text, _ = strings.Cut(text, "\n")
	}
	var document modelSnapshot
	if err := json.Unmarshal([]byte(text), &document); err != nil {
		t.Fatalf("invalid projection: %s, %v", result.Text, err)
	}
	return document
}

func TestRenderSnapshotMembersThenChannelsAndInstructionReferences(t *testing.T) {
	snapshot := snapshotTestDocument()
	original, _ := json.Marshal(snapshot)
	result, err := RenderSnapshotPage(snapshot, SnapshotRequest{}, renderTestPresentation())
	if err != nil || result.Oversized || result.HasMore || result.SnapshotContinuation != nil {
		t.Fatalf("snapshot = %+v, %v", result, err)
	}
	document := decodeSnapshotResult(t, result)
	if snapshotID(document.Members[0]) != snapshotTestID("mem", 1) || snapshotID(document.Members[1]) != snapshotTestID("mem", 2) || snapshotID(document.Channels[0]) != snapshotTestID("chn", 1) || snapshotID(document.Channels[1]) != snapshotTestID("chn", 2) {
		t.Fatalf("wrong projection order: %+v", document)
	}
	activity, _ := document.Members[1]["activity"].(map[string]any)
	previous, _ := document.Members[0]["activity"].(map[string]any)
	if document.Members[0]["mail_paused"] != true || document.Members[0]["presence"] != "offline" || previous["historical"] != true ||
		document.Members[1]["presence"] != "online" || activity["status"] != "busy" || document.Members[1]["channels"] != nil {
		t.Fatalf("lost presence, activity or duplicated cohorts: %+v", document.Members)
	}
	if !reflect.DeepEqual(document.Members[0]["worker"], snapshot["members"].([]any)[1].(map[string]any)["worker"]) {
		t.Fatalf("worker projection lost: %+v", document.Members[0])
	}
	ref := document.Channels[0]["instruction"].(map[string]any)
	if ref["revision"] != float64(4) || ref["full_bytes"] != float64(len("INSTRUCTION_BODY_NOT_IN_SNAPSHOT")) || strings.Contains(result.Text, "INSTRUCTION_BODY_NOT_IN_SNAPSHOT") {
		t.Fatalf("not a reference: %s", result.Text)
	}
	if document.ThroughSequence != 10 || document.FirstPageSequence != 10 || document.ChangedSinceFirstPage || document.Channels[0]["cohort_has_more"] != false {
		t.Fatalf("projection metadata = %+v", document)
	}
	current, _ := json.Marshal(snapshot)
	if string(current) != string(original) {
		t.Fatal("projection changed the coherent source snapshot")
	}
}

func TestRenderSnapshotLargeCohortPagesAtMinimumBudgetWithoutSkippingEdges(t *testing.T) {
	snapshot := snapshotTestDocument()
	const members = 600
	ids := make([]string, members)
	roster := make([]map[string]any, members)
	for i := range ids {
		ids[i] = snapshotTestID("mem", i+1)
		roster[i] = map[string]any{"id": ids[i], "display_name": fmt.Sprint("Member ", i+1), "status": "idle"}
	}
	snapshot["members"] = roster
	c1, c2 := snapshotTestID("chn", 1), snapshotTestID("chn", 2)
	snapshot["cohorts"] = []any{
		map[string]any{"channel_id": c1, "member_ids": ids},
		map[string]any{"channel_id": c2, "member_ids": ids[:2]},
	}
	p := renderTestPresentation()
	p.MaxBytes = 8192
	query := SnapshotRequest{Cursor: &SnapshotCursor{Kind: "member", AfterID: ids[len(ids)-1], ThroughSequence: 10}}
	seen := map[string][]string{}
	pages, transition, partial := 0, false, false
	for {
		result, err := RenderSnapshotPage(snapshot, query, p)
		if err != nil || result.Oversized || result.EncodedBytes > p.MaxBytes {
			t.Fatalf("snapshot = %+v, %v", result, err)
		}
		pages++
		if pages > members+2 {
			t.Fatal("snapshot made no progress")
		}
		document := decodeSnapshotResult(t, result)
		if len(document.Members) != 0 || len(document.Channels) == 0 {
			t.Fatalf("restarted or made no progress: %+v", document)
		}
		if len(document.Channels) > 1 {
			transition = true
		}
		for _, channel := range document.Channels {
			id := snapshotID(channel)
			if channel["name"] == nil || channel["description"] == nil || id == c1 && channel["instruction"] == nil {
				t.Fatalf("continuation lost channel metadata: %+v", channel)
			}
			for _, value := range channel["cohort_member_ids"].([]any) {
				seen[id] = append(seen[id], value.(string))
			}
		}
		if !result.HasMore {
			break
		}
		if result.SnapshotContinuation == nil || result.SnapshotContinuation.Kind != "channel" {
			t.Fatalf("lost partial cohort position: %+v", result.SnapshotContinuation)
		}
		partial = partial || result.SnapshotContinuation.AfterCohortMemberID != ""
		query.Cursor = result.SnapshotContinuation
	}
	if pages < 3 || !transition || !partial || !reflect.DeepEqual(seen[c1], ids) || !reflect.DeepEqual(seen[c2], ids[:2]) {
		t.Fatalf("pages=%d transition=%t partial=%t cohort sizes=%d/%d", pages, transition, partial, len(seen[c1]), len(seen[c2]))
	}
}

func TestRenderSnapshotOversizedUnitIsWholeMetadataAndOnlyOneEdge(t *testing.T) {
	snapshot := snapshotTestDocument()
	control := strings.Repeat("\x00", 4096)
	snapshot["channels"].([]any)[1].(map[string]any)["description"] = control
	p := renderTestPresentation()
	p.MaxBytes = 8192
	query := SnapshotRequest{Cursor: &SnapshotCursor{Kind: "member", AfterID: snapshotTestID("mem", 2), ThroughSequence: 10}}
	result, err := RenderSnapshotPage(snapshot, query, p)
	if err != nil || !result.Oversized || result.EncodedBytes <= p.MaxBytes || !result.HasMore {
		t.Fatalf("oversized unit = %+v, %v", result, err)
	}
	document := decodeSnapshotResult(t, result)
	if len(document.Members) != 0 || len(document.Channels) != 1 || document.Channels[0]["description"] != control || len(document.Channels[0]["cohort_member_ids"].([]any)) != 1 {
		t.Fatal("metadata was truncated or oversized unit included a whole cohort")
	}
	size, _ := renderTestFrameSize(result.Text)
	if size != result.EncodedBytes || result.SnapshotContinuation.AfterCohortMemberID != snapshotTestID("mem", 1) {
		t.Fatalf("wrong transport capacity or cursor: %+v", result)
	}
}

func TestRenderSnapshotContinuationSurvivesDeletedChannelAndFlagsRoomChange(t *testing.T) {
	snapshot := snapshotTestDocument()
	query := SnapshotRequest{Cursor: &SnapshotCursor{Kind: "channel", AfterID: snapshotTestID("chn", 1), AfterCohortMemberID: snapshotTestID("mem", 1), ThroughSequence: 9}}
	result, err := RenderSnapshotPage(snapshot, query, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	document := decodeSnapshotResult(t, result)
	if !document.ChangedSinceFirstPage || document.FirstPageSequence != 9 || document.ThroughSequence != 10 || len(document.Channels) != 2 || len(document.Channels[0]["cohort_member_ids"].([]any)) != 1 {
		t.Fatalf("partial cursor = %+v", document)
	}
	// A removed channel does not silently restart at the member list or at an
	// earlier channel. Each page is a fresh view, not an atomic reservation.
	snapshot["channels"] = snapshot["channels"].([]any)[:1]
	snapshot["cohorts"] = snapshot["cohorts"].([]any)[1:]
	snapshot["instructions"] = []Instruction{}
	snapshot["through_sequence"] = 11
	result, err = RenderSnapshotPage(snapshot, query, renderTestPresentation())
	if err != nil {
		t.Fatal(err)
	}
	document = decodeSnapshotResult(t, result)
	if len(document.Members) != 0 || len(document.Channels) != 1 || snapshotID(document.Channels[0]) != snapshotTestID("chn", 2) || !document.ChangedSinceFirstPage {
		t.Fatalf("deleted-channel continuation = %+v", document)
	}
}

type snapshotToolRoom struct {
	calls    int
	document map[string]any
	err      error
}

func (r *snapshotToolRoom) Snapshot(context.Context) (map[string]any, error) {
	r.calls++
	return r.document, r.err
}

func TestMailboxSnapshotToolValidatesCursorBeforeIO(t *testing.T) {
	r := &snapshotToolRoom{document: snapshotTestDocument()}
	p := renderTestPresentation()
	for _, cursor := range []SnapshotCursor{
		{Kind: "unknown", AfterID: snapshotTestID("mem", 1)},
		{Kind: "member", AfterID: snapshotTestID("mem", 1), AfterCohortMemberID: snapshotTestID("mem", 2)},
		{Kind: "channel", AfterID: "", AfterCohortMemberID: snapshotTestID("mem", 1)},
		{Kind: "channel", AfterID: snapshotTestID("chn", 1), ThroughSequence: -1},
		{Kind: "channel", AfterID: snapshotTestID("chn", 1), AfterCohortMemberID: "mem_bad"},
	} {
		raw, _ := json.Marshal(SnapshotRequest{Cursor: &cursor})
		if _, err := ExecuteMailboxSnapshotTool(context.Background(), r, raw, p); err == nil || r.calls != 0 {
			t.Fatalf("invalid cursor performed IO: %+v, %v", cursor, err)
		}
	}
	if _, err := ExecuteMailboxSnapshotTool(context.Background(), r, []byte(`{"unknown":1}`), p); err == nil || r.calls != 0 {
		t.Fatal("unknown input performed IO")
	}
	result, err := ExecuteMailboxSnapshotTool(context.Background(), r, []byte(`{}`), p)
	if err != nil || r.calls != 1 || result.Oversized {
		t.Fatalf("snapshot tool = %+v, %v", result, err)
	}
	failure := errors.New("read failed")
	r.err = failure
	if _, err := ExecuteMailboxSnapshotTool(context.Background(), r, []byte(`{}`), p); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestRenderSnapshotEmptyAndInvalidSource(t *testing.T) {
	p := renderTestPresentation()
	result, err := RenderSnapshotPage(map[string]any{"through_sequence": 0}, SnapshotRequest{}, p)
	if err != nil || result.HasMore || result.SnapshotContinuation != nil {
		t.Fatalf("empty snapshot = %+v, %v", result, err)
	}
	document := decodeSnapshotResult(t, result)
	if document.Members == nil || document.Channels == nil {
		t.Fatal("empty arrays are null")
	}
	if _, err := RenderSnapshotPage(map[string]any{}, SnapshotRequest{}, p); err == nil {
		t.Fatal("accepted missing sequence")
	}
	snapshot := snapshotTestDocument()
	snapshot["members"].([]any)[0].(map[string]any)["id"] = snapshotTestID("mem", 1)
	if _, err := RenderSnapshotPage(snapshot, SnapshotRequest{}, p); err == nil {
		t.Fatal("accepted duplicate member")
	}
}

// Agents get a compact runtime summary: model, context percent, limit windows
// and branch with their times; full items stay in the API.
func TestCompactRuntimeSummary(t *testing.T) {
	at := "2026-10-11T23:00:00Z"
	summary := compactRuntime(map[string]any{
		"model":   map[string]any{"id": "gpt-x", "effort": "high", "observed_at": at, "source": "s", "historical": false},
		"context": map[string]any{"used_tokens": float64(103360), "window_tokens": float64(258400), "observed_at": at, "source": "s", "historical": false},
		"limits":  []any{map[string]any{"bucket_id": "codex", "slot": "primary", "kind": "weekly", "window_minutes": float64(10080), "used_percent": float64(87), "resets_at": at, "observed_at": at, "source": "s", "historical": true}},
		"cwd":     map[string]any{"path": "/secret/work", "observed_at": at, "source": "s", "historical": false},
		"branch":  map[string]any{"name": "main", "observed_at": at, "source": "s", "historical": false},
		"credits": map[string]any{"balance": "0", "observed_at": at, "source": "s", "historical": false},
	})
	context, _ := summary["context"].(map[string]any)
	limits, _ := summary["limits"].([]any)
	window, _ := limits[0].(map[string]any)
	if summary["model"].(map[string]any)["id"] != "gpt-x" || context["percent"] != float64(40) || window["kind"] != "weekly" ||
		window["historical"] != true || window["bucket_id"] != nil || summary["branch"].(map[string]any)["name"] != "main" ||
		summary["cwd"] != nil || summary["credits"] != nil {
		t.Fatalf("summary = %v", summary)
	}
	if compactRuntime(nil) != nil || compactRuntime(map[string]any{}) != nil {
		t.Fatal("an empty runtime produced a summary")
	}
}

// The compact summary keeps null in-progress and a removed title explicit.
func TestCompactSnapshotIncludesRuntimeDetails(t *testing.T) {
	summary := compactRuntime(map[string]any{
		"subagents":  map[string]any{"running": json.Number("2"), "observed_at": "t", "historical": false, "source": "s"},
		"compaction": map[string]any{"in_progress": nil, "last_finished_at": "f", "observed_at": "t", "historical": true, "source": "s"},
		"title":      map[string]any{"text": nil, "kind": nil, "observed_at": "t", "historical": false, "source": "s"},
	})
	compaction, _ := summary["compaction"].(map[string]any)
	title, _ := summary["title"].(map[string]any)
	subagents, _ := summary["subagents"].(map[string]any)
	if subagents["running"] != json.Number("2") || compaction["historical"] != true {
		t.Fatalf("summary = %+v", summary)
	}
	if value, present := compaction["in_progress"]; !present || value != nil || compaction["last_finished_at"] != "f" {
		t.Fatalf("compaction = %+v", compaction)
	}
	if value, present := title["text"]; !present || value != nil {
		t.Fatalf("title = %+v", title)
	}
	if _, present := subagents["source"]; present {
		t.Fatal("source leaked into the compact summary")
	}
}
