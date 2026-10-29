package session

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

var epoch = time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

const testActingMember = "mem_00000000000000000000000000"
const testActingService = "svc_00000000000000000000000000"

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (clock *fakeClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *fakeClock) Advance(duration time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(duration)
}

func (clock *fakeClock) Set(now time.Time) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = now
}

func TestDefaults(t *testing.T) {
	manager, err := NewManager("instance-a", Config{})
	if err != nil {
		t.Fatal(err)
	}
	if manager.LeaseDuration() != 90*time.Second {
		t.Fatalf("lease = %s", manager.LeaseDuration())
	}
	if manager.HeartbeatRecommendation() != 30*time.Second {
		t.Fatalf("heartbeat = %s", manager.HeartbeatRecommendation())
	}
	if manager.ReapInterval() != 10*time.Second {
		t.Fatalf("reap interval = %s", manager.ReapInterval())
	}
}

func TestIssueIsDeterministic(t *testing.T) {
	clock := &fakeClock{now: epoch}
	handleRaw := make([]byte, handleBytes)
	for index := range handleRaw {
		handleRaw[index] = byte(index)
	}
	idRaw := make([]byte, 16)
	connectionRaw := make([]byte, 16)
	manager := newTestManager(t, "instance-a", clock, bytes.NewReader(append(append(handleRaw, idRaw...), connectionRaw...)))

	issued, err := manager.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: testActingMember, MemberEpoch: 3})
	if err != nil {
		t.Fatal(err)
	}
	if issued.Session.MemberEpoch != 3 {
		t.Fatalf("member epoch = %d, want 3", issued.Session.MemberEpoch)
	}
	wantHandle := base64.RawURLEncoding.EncodeToString(handleRaw)
	if got := string(issued.Handle); got != wantHandle {
		t.Fatalf("handle = %q, want %q", got, wantHandle)
	}
	if len(string(issued.Handle)) != handleChars || strings.Contains(string(issued.Handle), "=") {
		t.Fatalf("handle is not 43-character unpadded base64url: %q", string(issued.Handle))
	}
	if issued.Session.ID != "ses_00000000000000000000000000" {
		t.Fatalf("session ID = %q", issued.Session.ID)
	}
	if issued.Session.ExpiresAt != epoch.Add(DefaultLeaseDuration) {
		t.Fatalf("expiry = %s", issued.Session.ExpiresAt)
	}

	if got, err := manager.Lookup(issued.Handle); err != nil || got.ID != issued.Session.ID {
		t.Fatalf("lookup by issued handle = %#v, %v", got, err)
	}
}

func TestAuthenticateRenewalAndNonRenewingLookupBoundaries(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, manager, RoleOperator)

	clock.Advance(89 * time.Second)
	lookedUp, err := manager.Lookup(issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if lookedUp.ExpiresAt != epoch.Add(90*time.Second) {
		t.Fatal("non-renewing lookup changed expiry")
	}
	renewed, err := manager.Authenticate(issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.LastRenewedAt != epoch.Add(89*time.Second) || renewed.ExpiresAt != epoch.Add(179*time.Second) {
		t.Fatalf("renewed lease = %#v", renewed)
	}

	clock.Advance(90 * time.Second)
	if _, err := manager.Authenticate(issued.Handle); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("authenticate at exact expiry = %v", err)
	}
}

func TestRepeatedHeartbeatKeepsLongLivedSessionActive(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, manager, RoleAgent)
	for index := 1; index <= 240; index++ {
		clock.Advance(DefaultHeartbeatRecommendation)
		snapshot, err := manager.Heartbeat(issued.Handle)
		if err != nil {
			t.Fatalf("heartbeat %d: %v", index, err)
		}
		want := epoch.Add(time.Duration(index)*DefaultHeartbeatRecommendation + DefaultLeaseDuration)
		if snapshot.ExpiresAt != want {
			t.Fatalf("heartbeat %d expiry = %s, want %s", index, snapshot.ExpiresAt, want)
		}
	}
}

func TestConnectionTimeoutAppliesToExistingAndFutureSessions(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(2))
	first := mustIssue(t, manager, RoleAgent)
	clock.Advance(2 * time.Second)
	if _, err := manager.Heartbeat(first.Handle); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetConnectionTimeout(12 * time.Second); err != nil {
		t.Fatal(err)
	}
	if manager.LeaseDuration() != 12*time.Second || manager.HeartbeatRecommendation() != 4*time.Second {
		t.Fatalf("timeout=%s heartbeat=%s", manager.LeaseDuration(), manager.HeartbeatRecommendation())
	}
	current, err := manager.Lookup(first.Handle)
	if err != nil || current.ExpiresAt != epoch.Add(14*time.Second) {
		t.Fatalf("existing expiry=%s err=%v", current.ExpiresAt, err)
	}
	second := mustIssue(t, manager, RoleOperator)
	if second.Session.ExpiresAt != epoch.Add(14*time.Second) {
		t.Fatalf("future expiry=%s", second.Session.ExpiresAt)
	}
	if err := manager.SetConnectionTimeout(9 * time.Second); err == nil {
		t.Fatal("accepted timeout below the configured minimum")
	}
}

func TestExpiryAndReapAreIdempotent(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(2))
	first := mustIssue(t, manager, RoleAgent)
	second := mustIssue(t, manager, RoleOperator)
	clock.Advance(DefaultLeaseDuration)

	expired := manager.ReapExpired()
	if len(expired) != 2 {
		t.Fatalf("reaped %d sessions, want 2", len(expired))
	}
	if again := manager.ReapExpired(); len(again) != 0 {
		t.Fatalf("second reap returned %d sessions", len(again))
	}
	if _, err := manager.Lookup(first.Handle); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("first lookup = %v", err)
	}
	one, err := manager.Expire(first.Handle)
	if err != nil || one.Status != StatusExpired || one.ClosedAt != epoch.Add(DefaultLeaseDuration) {
		t.Fatalf("idempotent expiry = %#v, %v", one, err)
	}
	two, err := manager.Expire(second.Handle)
	if err != nil || two.Status != StatusExpired {
		t.Fatalf("second expiry = %#v, %v", two, err)
	}
}

func TestCloseAndRevokePreserveFirstTerminalState(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(2))
	closedIssue := mustIssue(t, manager, RoleOperator)
	revokedIssue := mustIssue(t, manager, RoleAgent)

	closed, err := manager.Close(closedIssue.Handle)
	if err != nil || closed.Status != StatusClosed {
		t.Fatalf("close = %#v, %v", closed, err)
	}
	closedAgain, err := manager.Revoke(closedIssue.Handle)
	if err != nil || closedAgain.Status != StatusClosed || closedAgain.ClosedAt != closed.ClosedAt {
		t.Fatalf("terminal close changed = %#v, %v", closedAgain, err)
	}
	if _, err := manager.Authenticate(closedIssue.Handle); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("closed authenticate = %v", err)
	}

	revoked, err := manager.Revoke(revokedIssue.Handle)
	if err != nil || revoked.Status != StatusRevoked {
		t.Fatalf("revoke = %#v, %v", revoked, err)
	}
	if _, err := manager.Authenticate(revokedIssue.Handle); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("revoked authenticate = %v", err)
	}
}

func TestRevokeBySessionIDWithoutBearerRecovery(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, manager, RoleAgent)

	revoked, err := manager.RevokeID(issued.Session.ID)
	if err != nil || revoked.Status != StatusRevoked {
		t.Fatalf("revoke by ID = %#v, %v", revoked, err)
	}
	if _, err := manager.Authenticate(issued.Handle); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("authenticate after ID revoke = %v", err)
	}
	if _, err := manager.RevokeID("ses_invalid"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("invalid ID revoke = %v", err)
	}
	unknown := "ses_00000000000000000000000001"
	if _, err := manager.RevokeID(unknown); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("unknown ID revoke = %v", err)
	}
}

func TestReplacementKeepsOldHandleDistinctAndIssuesConnectionID(t *testing.T) {
	manager, err := NewManager("instance-replacement", Config{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := manager.Issue(IssueRequest{Role: RoleOperator})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Session.ConnectionID) != 32 {
		t.Fatalf("connection_id = %q", first.Session.ConnectionID)
	}
	if _, err := manager.ReplaceID(first.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Lookup(first.Handle); !errors.Is(err, ErrSessionReplaced) {
		t.Fatalf("old handle error = %v", err)
	}
}

func TestExpiredLeaseWinsOverLateExplicitTransition(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(2))
	lateClose := mustIssue(t, manager, RoleOperator)
	lateRevoke := mustIssue(t, manager, RoleAgent)
	clock.Advance(DefaultLeaseDuration)

	closed, err := manager.Close(lateClose.Handle)
	if err != nil || closed.Status != StatusExpired {
		t.Fatalf("late close = %#v, %v", closed, err)
	}
	revoked, err := manager.Revoke(lateRevoke.Handle)
	if err != nil || revoked.Status != StatusExpired {
		t.Fatalf("late revoke = %#v, %v", revoked, err)
	}
}

func TestTerminalTimestampDoesNotMoveBehindLastRenewal(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, manager, RoleAgent)
	clock.Set(epoch.Add(-time.Hour))
	closed, err := manager.Close(issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if closed.ClosedAt != epoch {
		t.Fatalf("closed at = %s, want last renewal %s", closed.ClosedAt, epoch)
	}
}

func TestManagerInstancesAreIsolated(t *testing.T) {
	clock := &fakeClock{now: epoch}
	first := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, first, RoleAgent)
	second := newTestManager(t, "instance-b", clock, deterministicEntropy(1))

	if _, err := second.Lookup(issued.Handle); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("new manager accepted previous instance handle: %v", err)
	}
	if issued.Session.ServerInstanceID != "instance-a" || second.ServerInstanceID() != "instance-b" {
		t.Fatal("server instance binding is incorrect")
	}
}

func TestStrictAuthorizationParsing(t *testing.T) {
	raw := make([]byte, handleBytes)
	handle := base64.RawURLEncoding.EncodeToString(raw)
	value := AuthorizationScheme + " " + handle

	credential, err := ParseAuthorizationValues([]string{value})
	if err != nil || string(credential) != handle {
		t.Fatalf("valid header = %v, %v", credential, err)
	}
	header := http.Header{"Authorization": []string{value}}
	if _, err := ParseAuthorizationHeader(header); err != nil {
		t.Fatalf("valid http.Header: %v", err)
	}

	invalid := [][]string{
		nil,
		{},
		{value, value},
		{"Bearer " + handle},
		{"teamupsession " + handle},
		{AuthorizationScheme + "  " + handle},
		{AuthorizationScheme + "\t" + handle},
		{" " + value},
		{value + " "},
		{value + "," + value},
		{AuthorizationScheme + " " + handle + "="},
		{AuthorizationScheme + " " + handle[:len(handle)-1]},
		{AuthorizationScheme + " " + strings.Repeat("!", handleChars)},
	}
	for _, values := range invalid {
		_, err := ParseAuthorizationValues(values)
		if !errors.Is(err, ErrInvalidAuthorization) {
			t.Errorf("ParseAuthorizationValues(%q) = %v", values, err)
		}
	}

	duplicateKeys := http.Header{
		"Authorization": []string{value},
		"authorization": []string{value},
	}
	if _, err := ParseAuthorizationHeader(duplicateKeys); !errors.Is(err, ErrInvalidAuthorization) {
		t.Fatalf("case-varied duplicate header = %v", err)
	}
}

func TestConcurrentAuthenticateAndRevoke(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "instance-a", clock, deterministicEntropy(1))
	issued := mustIssue(t, manager, RoleAgent)

	const workers = 64
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wait sync.WaitGroup
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := manager.Authenticate(issued.Handle)
			if err != nil && !errors.Is(err, ErrSessionRevoked) {
				errs <- err
			}
		}()
	}
	close(start)
	if _, err := manager.Revoke(issued.Handle); err != nil {
		t.Fatal(err)
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("authenticate result: %v", err)
	}
	if _, err := manager.Authenticate(issued.Handle); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("final authenticate = %v", err)
	}
}

func TestConfigurationAndInputValidation(t *testing.T) {
	if _, err := NewManager("", Config{}); err == nil {
		t.Fatal("accepted empty server instance")
	}
	if _, err := NewManager("instance", Config{LeaseDuration: -time.Second}); err == nil {
		t.Fatal("accepted negative lease")
	}
	if _, err := NewManager("instance", Config{
		LeaseDuration: time.Second, HeartbeatRecommendation: time.Second,
	}); err == nil {
		t.Fatal("accepted heartbeat equal to lease")
	}
	manager := newTestManager(t, "instance", &fakeClock{now: epoch}, deterministicEntropy(1))
	if _, err := manager.Issue(IssueRequest{Role: RoleService}); err == nil {
		t.Fatal("accepted service role without a service identity")
	}
	serviceID := testActingService
	service, err := manager.Issue(IssueRequest{Role: RoleService, ActingServiceID: serviceID})
	if err != nil || service.Session.ActingServiceID != serviceID || service.Session.ActingMemberID != "" {
		t.Fatalf("service issue = %#v, %v", service, err)
	}
	if _, err := manager.Lookup(Credential("secret")); !errors.Is(err, ErrInvalidAuthorization) {
		t.Fatalf("malformed credential = %v", err)
	}
	if _, err := manager.Issue(IssueRequest{Role: RoleAgent, MemberEpoch: 1}); err == nil {
		t.Fatal("accepted agent without acting member")
	}
	if _, err := manager.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: "invalid", MemberEpoch: 1}); err == nil {
		t.Fatal("accepted invalid agent acting member")
	}
	if _, err := manager.Issue(IssueRequest{Role: RoleAgent, ActingMemberID: testActingMember}); err == nil {
		t.Fatal("accepted an agent session without a member epoch")
	}
	if _, err := manager.Issue(IssueRequest{Role: RoleService, ActingServiceID: serviceID, MemberEpoch: 1}); err == nil {
		t.Fatal("accepted a member epoch on a service session")
	}
	if _, err := manager.Issue(IssueRequest{Role: RoleOperator, ActingMemberID: "invalid"}); err == nil {
		t.Fatal("accepted invalid operator acting member")
	}
}

func newTestManager(t *testing.T, instance string, clock Clock, entropy *bytes.Reader) *Manager {
	t.Helper()
	manager, err := NewManager(instance, Config{Clock: clock, Entropy: entropy})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func deterministicEntropy(sessions int) *bytes.Reader {
	const perSession = handleBytes + 16 + 16
	data := make([]byte, sessions*perSession)
	for index := 0; index < sessions; index++ {
		data[index*perSession] = byte(index)
		data[index*perSession+handleBytes] = byte(index)
		data[index*perSession+handleBytes+16] = byte(index)
	}
	return bytes.NewReader(data)
}

func mustIssue(t *testing.T, manager *Manager, role Role) Issued {
	t.Helper()
	request := IssueRequest{Role: role}
	if role == RoleAgent {
		request.ActingMemberID = testActingMember
		request.MemberEpoch = 1
	}
	issued, err := manager.Issue(request)
	if err != nil {
		t.Fatal(err)
	}
	return issued
}

func TestPeekDoesNotRenewOrTerminalize(t *testing.T) {
	clock := &fakeClock{now: epoch}
	manager := newTestManager(t, "peek", clock, deterministicEntropy(3))
	for _, role := range []Role{RoleOperator, RoleAgent, RoleService} {
		request := IssueRequest{Role: role}
		if role == RoleAgent {
			request.ActingMemberID = testActingMember
			request.MemberEpoch = 1
		}
		if role == RoleService {
			request.ActingServiceID = testActingService
		}
		issued, err := manager.Issue(request)
		if err != nil {
			t.Fatal(err)
		}
		before := manager.byHandle[issued.Handle].session
		clock.Advance(time.Second)
		if got, ok := manager.Peek(issued.Handle); !ok || got != role {
			t.Fatalf("role=%s peek=%s,%v", role, got, ok)
		}
		if got := manager.byHandle[issued.Handle].session; got.LastRenewedAt != before.LastRenewedAt || got.ExpiresAt != before.ExpiresAt {
			t.Fatal("peek renewed session")
		}
		clock.Set(before.ExpiresAt)
		if _, ok := manager.Peek(issued.Handle); ok {
			t.Fatal("expired handle accepted")
		}
		if got := manager.byHandle[issued.Handle].session; got.Status != StatusActive || !got.ClosedAt.IsZero() {
			t.Fatal("peek terminalized expired record")
		}
		clock.Set(epoch)
	}
	if _, ok := manager.Peek("invalid"); ok {
		t.Fatal("invalid handle accepted")
	}
}
