package chat

import (
	"encoding/json"
	"testing"
)

func TestWorkerContextLatestReportInMemberAndLive(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "context-projection")
	host, actor := installWorkerHost(t, room)
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	_, _ = room.repo.DrainLive(observer)
	for _, expected := range []string{
		`{"used_tokens":80000,"window_tokens":200000}`,
		`{"used_tokens":12000,"window_tokens":null}`,
		`null`,
	} {
		report := validWorkerReport()
		if err := json.Unmarshal([]byte(expected), &report.Context); err != nil {
			t.Fatal(err)
		}
		if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report); err != nil {
			t.Fatal(err)
		}
		member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
		if err != nil {
			t.Fatal(err)
		}
		assertWorkerContextWire(t, "member", member, expected)
		live, err := room.repo.DrainLive(observer)
		if err != nil || len(live) != 1 || live[0].Kind != "live.member" || live[0].Member == nil {
			t.Fatalf("live publication = %+v, %v", live, err)
		}
		assertWorkerContextWire(t, "live.member", live[0].Member.Member, expected)
	}
}

func assertWorkerContextWire(t *testing.T, label string, member Member, expected string) {
	t.Helper()
	data, err := json.Marshal(member)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Worker map[string]json.RawMessage `json:"worker"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if got := string(wire.Worker["context"]); got != expected {
		t.Errorf("%s worker.context = %q; want %s", label, got, expected)
	}
}
