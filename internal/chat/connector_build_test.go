package chat

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

const (
	serverRevision = "0123456789abcdef0123456789abcdef01234567"
	olderRevision  = "fedcba9876543210fedcba9876543210fedcba98"
)

func attachWithBuild(t *testing.T, room *roomFixture, subject string, build *buildinfo.Identity) AgentAttachment {
	t.Helper()
	request := testAgentRequest(subject)
	request.ConnectorBuild = build
	attached, err := room.attachAgent(request)
	if err != nil {
		t.Fatal(err)
	}
	return attached
}

func buildStateOf(t *testing.T, room *roomFixture, memberID string) string {
	t.Helper()
	member, err := room.repo.GetMember(room.ctx, memberID)
	if err != nil {
		t.Fatal(err)
	}
	return member.ConnectorBuildState
}

// The state describes an online agent's current session: same for an
// identical clean revision, different for two clean unequal ones, and
// unknown for no report (an old connector), a dirty build or an unknown
// revision. Offline agents and humans have none.
func TestConnectorBuildStateOfTheCurrentSession(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.SetServerBuild(buildinfo.Identity{Revision: serverRevision})
	for name, test := range map[string]struct {
		report *buildinfo.Identity
		want   string
	}{
		"same":      {&buildinfo.Identity{Revision: serverRevision}, "same"},
		"different": {&buildinfo.Identity{Revision: olderRevision}, "different"},
		"no report": {nil, "unknown"},
		"dirty":     {&buildinfo.Identity{Revision: olderRevision, Dirty: true}, "unknown"},
		"dev":       {&buildinfo.Identity{Revision: "unknown", Dirty: true}, "unknown"},
		"short":     {&buildinfo.Identity{Revision: "abc1234"}, "unknown"},
	} {
		attached := attachWithBuild(t, room, "build-"+name, test.report)
		if attached.Member.ConnectorBuildState != test.want {
			t.Errorf("%s: attach projection = %q, want %q", name, attached.Member.ConnectorBuildState, test.want)
		}
		if got := buildStateOf(t, room, attached.Member.ID); got != test.want {
			t.Errorf("%s: member read = %q, want %q", name, got, test.want)
		}
		if _, err := room.repo.CloseSession(room.ctx, attached.Issued.Handle); err != nil {
			t.Fatal(err)
		}
		if got := buildStateOf(t, room, attached.Member.ID); got != "" {
			t.Errorf("%s: an offline agent has state %q", name, got)
		}
	}
}

// A reconnect never inherits the previous session's report: the new attach
// replaces it, including by a connector that reports nothing.
func TestConnectorBuildStateResetsOnANewAttach(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.SetServerBuild(buildinfo.Identity{Revision: serverRevision})
	first := attachWithBuild(t, room, "reset", &buildinfo.Identity{Revision: olderRevision})
	if first.Member.ConnectorBuildState != "different" {
		t.Fatalf("first = %q", first.Member.ConnectorBuildState)
	}
	if _, err := room.repo.CloseSession(room.ctx, first.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	second := attachWithBuild(t, room, "reset", &buildinfo.Identity{Revision: serverRevision})
	if second.Member.ConnectorBuildState != "same" {
		t.Fatalf("after a matching reattach = %q", second.Member.ConnectorBuildState)
	}
	if _, err := room.repo.CloseSession(room.ctx, second.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	third := attachWithBuild(t, room, "reset", nil)
	if third.Member.ConnectorBuildState != "unknown" {
		t.Fatalf("after a silent reattach = %q", third.Member.ConnectorBuildState)
	}
}

// The live member events carry the same state as the member read.
func TestLiveMemberCarriesTheConnectorBuildState(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.SetServerBuild(buildinfo.Identity{Revision: serverRevision})
	attached := attachWithBuild(t, room, "live", &buildinfo.Identity{Revision: olderRevision})
	room.repo.live.mu.Lock()
	projected := room.repo.live.memberProjectionLocked(attached.Member.ID)
	room.repo.live.mu.Unlock()
	if projected.Member.ConnectorBuildState != "different" {
		t.Fatalf("live member = %q", projected.Member.ConnectorBuildState)
	}
}
