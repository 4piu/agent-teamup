package session

import (
	"testing"
	"time"
)

func TestAgentCurrentClaimAndTerminalTransitions(t *testing.T) {
	for _, end := range []string{"close", "revoke", "replace", "expire", "reap", "lookup"} {
		t.Run(end, func(t *testing.T) {
			m, _ := NewManager("server", Config{})
			member := "mem_00000000000000000000000000"
			a, err := m.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: member, MemberEpoch: 1})
			if err != nil {
				t.Fatal(err)
			}
			b, err := m.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: member, MemberEpoch: 1})
			if err != nil {
				t.Fatal(err)
			}
			if !m.ClaimAgent(member, a.Session.ID, "") || m.ClaimAgent(member, b.Session.ID, "") {
				t.Fatal("claim fence")
			}
			if !m.ClaimAgent(member, b.Session.ID, a.Session.ID) {
				t.Fatal("replacement claim")
			}
			m.Close(a.Handle)
			if m.CurrentAgent(member) != b.Session.ID {
				t.Fatal("old end cleared successor")
			}
			if _, ok := m.Active(b.Session.ID, time.Now()); !ok {
				t.Fatal("active absent")
			}
			if _, ok := m.Active(b.Session.ID, b.Session.ExpiresAt); ok {
				t.Fatal("expiry is exclusive")
			}
			if len(m.ForMember(member)) != 1 {
				t.Fatal("active member sessions")
			}
			switch end {
			case "close":
				m.Close(b.Handle)
			case "revoke":
				m.RevokeID(b.Session.ID)
			case "replace":
				m.ReplaceID(b.Session.ID)
			case "expire":
				m.Expire(b.Handle)
			case "reap", "lookup":
				m.mu.Lock()
				m.byHandle[b.Handle].session.ExpiresAt = time.Now().Add(-time.Second)
				m.mu.Unlock()
				if end == "reap" {
					m.ReapExpired()
				} else {
					m.Lookup(b.Handle)
				}
			}
			if m.CurrentAgent(member) != "" || len(m.ForMember(member)) != 0 {
				t.Fatal("terminal entry remains")
			}
			if _, ok := m.Active(b.Session.ID, time.Now()); ok {
				t.Fatal("terminal active")
			}
		})
	}
}

func TestAgentSessionSnapshotsAndClaimRefusal(t *testing.T) {
	m, err := NewManager("server", Config{})
	if err != nil {
		t.Fatal(err)
	}
	member := "mem_00000000000000000000000000"
	a, err := m.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: member, MemberEpoch: 1})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := m.Issue(IssueRequest{Role: RoleOperator, ActingMemberID: member})
	if err != nil {
		t.Fatal(err)
	}
	if !m.ClaimAgent(member, a.Session.ID, "") {
		t.Fatal("first claim")
	}
	if m.ClaimAgent(member, operator.Session.ID, "different") || m.CurrentAgent(member) != a.Session.ID {
		t.Fatal("refused claim changed current")
	}
	before, _ := m.Active(a.Session.ID, a.Session.IssuedAt)
	after, ok := m.Active(a.Session.ID, a.Session.ExpiresAt.Add(-time.Nanosecond))
	if !ok || !after.ExpiresAt.Equal(before.ExpiresAt) || !after.LastRenewedAt.Equal(before.LastRenewedAt) {
		t.Fatal("read renewed session")
	}
	sessions := m.ForMember(member)
	if len(sessions) != 2 {
		t.Fatalf("all active roles: %#v", sessions)
	}
	for _, snapshot := range sessions {
		if snapshot.ID != a.Session.ID && snapshot.ID != operator.Session.ID {
			t.Fatal("wrong member")
		}
	}
	if got := m.ForMember("other"); len(got) != 0 {
		t.Fatal("other member's sessions")
	}
	m.mu.Lock()
	m.byHandle[a.Handle].session.ServerInstanceID = "other-server"
	m.mu.Unlock()
	if _, ok := m.Active(a.Session.ID, a.Session.IssuedAt); ok {
		t.Fatal("other server accepted")
	}
	if _, ok := m.Active("missing", a.Session.IssuedAt); ok {
		t.Fatal("missing accepted")
	}
}
