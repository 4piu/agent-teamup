package session

import (
	"errors"
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// A reference state machine checks the retained authentication result as well
// as the current-key index across replacement, closure, expiry and restart.
func TestHumanSessionModel(t *testing.T) {
	clock := &fakeClock{now: epoch}
	entropy := deterministicEntropy(500)
	manager := newTestManager(t, "human-model", clock, entropy)
	var retired []Credential
	type modelSession struct {
		issued  Issued
		status  Status
		ended   time.Time
		expires time.Time
		key     HumanKey
	}
	model := map[string]*modelSession{}
	keys := []HumanKey{{Member: testActingMember, Client: "client-a", Tab: "tab-a"}, {Member: testActingMember, Client: "client-a", Tab: "tab-b"}, {Member: testActingMember, Client: "client-b", Tab: "tab-a"}}
	current := map[HumanKey]string{}
	rng := rand.New(rand.NewSource(2195))
	for step := 0; step < 500; step++ {
		now := clock.Now()
		for _, m := range model {
			if m.status == StatusActive && !now.Before(m.expires) {
				m.status = StatusExpired
				m.ended = now
				delete(current, m.key)
			}
		}
		manager.ReapExpired()
		key := keys[rng.Intn(len(keys))]
		switch rng.Intn(7) {
		case 0, 1:
			issued, err := manager.Issue(IssueRequest{Role: RoleOperator, ActingMemberID: testActingMember, HumanKey: &key})
			if err != nil {
				t.Fatal(err)
			}
			if old := current[key]; old != "" {
				if _, err := manager.ReplaceID(old); err != nil {
					t.Fatal(err)
				}
				model[old].status = StatusReplaced
				model[old].ended = now
			}
			manager.IndexHumanSession(key, issued.Session.ID)
			current[key] = issued.Session.ID
			model[issued.Session.ID] = &modelSession{issued: issued, status: StatusActive, expires: now.Add(manager.LeaseDuration()), key: key}
		case 2:
			if id := current[key]; id != "" {
				m := model[id]
				if _, err := manager.Close(m.issued.Handle); err != nil {
					t.Fatal(err)
				}
				m.status = StatusClosed
				m.ended = now
				delete(current, key)
			}
		case 3:
			if id := current[key]; id != "" {
				m := model[id]
				if _, err := manager.Heartbeat(m.issued.Handle); err != nil {
					t.Fatal(err)
				}
				m.expires = now.Add(manager.LeaseDuration())
			}
		case 4:
			clock.Advance(31 * time.Second)
		case 6:
			for _, m := range model {
				retired = append(retired, m.issued.Handle)
			}
			model = map[string]*modelSession{}
			current = map[HumanKey]string{}
			manager = newTestManager(t, fmt.Sprintf("restart-%d", step), clock, entropy)

		case 5:
			manager.PurgeEnded()
			for id, m := range model {
				if m.status != StatusActive && !m.ended.After(now.Add(-manager.LeaseDuration())) {
					delete(model, id)
					if _, err := manager.Lookup(m.issued.Handle); !errors.Is(err, ErrUnauthenticated) {
						t.Fatalf("purged handle: %v", err)
					}
				}
			}
		}
		now = clock.Now()
		manager.ReapExpired()
		for _, m := range model {
			if m.status == StatusActive && !now.Before(m.expires) {
				m.status = StatusExpired
				m.ended = now
				delete(current, m.key)
			}
		}

		for _, handle := range retired {
			if _, err := manager.Lookup(handle); !errors.Is(err, ErrUnauthenticated) {
				t.Fatalf("step %d restart revived an old handle: %v", step, err)
			}
		}
		live := map[HumanKey]int{}
		for _, snapshot := range manager.Snapshots() {
			if snapshot.Status == StatusActive {
				live[*snapshot.HumanKey]++
			}
		}
		for key, count := range live {
			if count != 1 || current[key] == "" {
				t.Fatalf("step %d key %v has %d live sessions", step, key, count)
			}
		}
		for _, key := range keys {
			_, ok := manager.CurrentHumanSession(key)
			if ok != (current[key] != "") {
				t.Fatalf("step %d stale index for %v", step, key)
			}
		}

		for k, id := range current {
			got, ok := manager.CurrentHumanSession(k)
			if !ok || got.ID != id {
				t.Fatalf("step %d current = %v,%v want %s", step, got, ok, id)
			}
		}
		for _, m := range model {
			got, err := manager.Lookup(m.issued.Handle)
			if got.Status != m.status || !errors.Is(err, statusError(m.status)) {
				t.Fatalf("step %d state %s got %s/%v", step, m.status, got.Status, err)
			}
		}
	}
	restarted := newTestManager(t, "restarted", clock, deterministicEntropy(43))
	for _, m := range model {
		if _, err := restarted.Lookup(m.issued.Handle); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("restart retained handle: %v", err)
		}
	}
}

func TestHumanSessionPurgeKeepsSuccessorIndex(t *testing.T) {
	clock := &fakeClock{now: epoch}
	m := newTestManager(t, "purge", clock, deterministicEntropy(7))
	key := HumanKey{Member: testActingMember, Client: "client", Tab: "tab"}
	old, err := m.Issue(IssueRequest{Role: RoleOperator, ActingMemberID: testActingMember, HumanKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	m.IndexHumanSession(key, old.Session.ID)
	m.ReplaceID(old.Session.ID)
	clock.Advance(DefaultLeaseDuration)
	fresh, err := m.Issue(IssueRequest{Role: RoleOperator, ActingMemberID: testActingMember, HumanKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	m.IndexHumanSession(key, fresh.Session.ID)
	m.PurgeEnded()
	if got, ok := m.CurrentHumanSession(key); !ok || got.ID != fresh.Session.ID {
		t.Fatalf("successor removed: %v %v", got, ok)
	}
	if _, err := m.Lookup(old.Handle); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestPurgeEndedUsesCurrentConnectionTimeout(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "live-timeout", clock, deterministicEntropy(2))
	issued := mustIssue(t, manager, RoleOperator)
	manager.Close(issued.Handle)
	clock.Advance(15 * time.Second)
	if err := manager.SetConnectionTimeout(20 * time.Second); err != nil {
		t.Fatal(err)
	}
	manager.PurgeEnded()
	if _, err := manager.Lookup(issued.Handle); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("purged before current timeout: %v", err)
	}
	clock.Advance(5 * time.Second)
	manager.PurgeEnded()
	if _, err := manager.Lookup(issued.Handle); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("retained after current timeout: %v", err)
	}
}
