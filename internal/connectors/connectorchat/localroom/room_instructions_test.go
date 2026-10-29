package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const roomPolicyFixtureID = "prj_00000000000000000000000000"
const roomPolicyFixtureJSON = `{"room_id":"prj_00000000000000000000000000","text":"base policy","revision":1,"author_role":"operator","author_member_id":null,"updated_at":"2026-10-16T00:00:00Z"}`

func roomPolicyFixture(revision int64, text string) *connectorchat.RoomInstructions {
	value := &connectorchat.RoomInstructions{RoomID: roomPolicyFixtureID, Revision: revision, Text: text}
	if revision > 0 {
		role := "operator"
		stamp := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
		value.AuthorRole = &role
		value.UpdatedAt = &stamp
	}
	return value
}
func policySnapshot(revision int64, text string) connectorchat.ContextSnapshot {
	return connectorchat.ContextSnapshot{RoomInstructions: roomPolicyFixture(revision, text)}
}
func policyFrame(text string) (int, error) {
	body, err := json.Marshal(map[string]string{"text": text})
	return len(body), err
}

func TestRoomPolicyStateCoalescesClearAndSelectivelyConsumes(t *testing.T) {
	room := testRoom(&http.Client{})
	if err := room.applyContext(policySnapshot(0, ""), 1); err != nil || room.PendingRoomInstructions() != nil {
		t.Fatalf("uninitialized queued=%v", err)
	}
	first := policySnapshot(1, "first")
	if err := room.applyContext(first, 1); err != nil {
		t.Fatal(err)
	}
	selection := room.PendingRoomInstructions()
	if selection == nil {
		t.Fatal("initial body not queued")
	}
	selection.Instructions.Text = "outside"
	*selection.Instructions.AuthorRole = "system"
	if got := room.CurrentRoomInstructions(); got.Text != "first" || *got.AuthorRole != "operator" {
		t.Fatal("copy aliases local state")
	}
	if err := room.applyContext(first, 1); err != nil || room.PendingRoomInstructions() == nil {
		t.Fatalf("unchanged before presentation lost body: %v", err)
	}
	old := room.PendingRoomInstructions()
	for _, next := range []connectorchat.ContextSnapshot{policySnapshot(2, "unseen"), policySnapshot(3, "")} {
		if err := room.applyContext(next, 1); err != nil {
			t.Fatal(err)
		}
	}
	if room.ConsumePresentedRoomInstructions(old) {
		t.Fatal("old render consumed newer clear")
	}
	latest := room.PendingRoomInstructions()
	if latest.Instructions.Revision != 3 || latest.Instructions.Text != "" {
		t.Fatalf("latest=%+v", latest)
	}
	result, err := connectorchat.RenderRoomInstructions(*latest, connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: policyFrame})
	if err != nil || room.PendingRoomInstructions() == nil {
		t.Fatalf("render drained=%v", err)
	}
	if !room.ConsumePresentedRoomInstructions(result.PresentedRoomInstructions) || room.PendingRoomInstructions() != nil {
		t.Fatal("successful clear not consumed")
	}
	if err := room.applyContext(policySnapshot(3, ""), 1); err != nil || room.PendingRoomInstructions() != nil {
		t.Fatalf("unchanged after presentation repeated: %v", err)
	}
	for _, stale := range []connectorchat.ContextSnapshot{policySnapshot(2, "stale"), policySnapshot(0, "")} {
		if err := room.applyContext(stale, 1); err != nil {
			t.Fatal(err)
		}
	}
	if got := room.CurrentRoomInstructions(); got.Revision != 3 || got.Text != "" {
		t.Fatalf("regressed current=%+v", got)
	}
	if err := room.applyContext(policySnapshot(3, "inconsistent"), 1); err == nil {
		t.Fatal("same revision changed body")
	}
	wrong := policySnapshot(4, "wrong room")
	wrong.RoomInstructions.RoomID = "prj_00000000000000000000000004"
	if err := room.applyContext(wrong, 1); err == nil {
		t.Fatal("changed room identity accepted")
	}
}

func TestRoomPolicyConcurrentPresentationAndGeneration(t *testing.T) {
	room := testRoom(&http.Client{})
	if err := room.applyContext(policySnapshot(1, "rendering"), 1); err != nil {
		t.Fatal(err)
	}
	selected, finish := make(chan struct{}), make(chan struct{})
	done := make(chan bool, 1)
	go func() {
		shown := room.PendingRoomInstructions()
		close(selected)
		<-finish
		done <- room.ConsumePresentedRoomInstructions(shown)
	}()
	<-selected
	if err := room.applyContext(policySnapshot(2, "arrived while rendering"), 1); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if <-done {
		t.Fatal("concurrent edit consumed")
	}
	stale := room.PendingRoomInstructions()
	room.mu.Lock()
	room.session.generation = 2
	room.mu.Unlock()
	if room.ConsumePresentedRoomInstructions(stale) {
		t.Fatal("prior session consumed policy")
	}
	if err := room.applyContext(policySnapshot(9, "old session response"), 1); err != nil {
		t.Fatal(err)
	}
	if room.CurrentRoomInstructions().Revision != 2 {
		t.Fatal("stale generation replaced current")
	}
	current := room.PendingRoomInstructions()
	if current.SessionGeneration != 2 || !room.ConsumePresentedRoomInstructions(current) {
		t.Fatal("current generation could not consume")
	}
	room.mu.Lock()
	room.closed = true
	room.mu.Unlock()
	if room.CurrentRoomInstructions() != nil || room.PendingRoomInstructions() != nil || room.ConsumePresentedRoomInstructions(current) {
		t.Fatal("closed room exposed/consumed policy")
	}
}

func TestRoomPolicyFailedAndWithheldPresentationStayPending(t *testing.T) {
	room := testRoom(&http.Client{})
	if err := room.applyContext(policySnapshot(1, strings.Repeat("<>&\"\x00", 3000)), 1); err != nil {
		t.Fatal(err)
	}
	p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: policyFrame}
	result, err := connectorchat.DecorateRoomInstructions(connectorchat.RenderedMailbox{Text: "base"}, room.PendingRoomInstructions(), p)
	if err != nil || result.PresentedRoomInstructions != nil || room.ConsumePresentedRoomInstructions(result.PresentedRoomInstructions) || room.PendingRoomInstructions() == nil {
		t.Fatalf("withheld consumed: %v", err)
	}
	p.EncodedSize = func(string) (int, error) { return 0, errors.New("output failure") }
	result, err = connectorchat.RenderRoomInstructions(*room.PendingRoomInstructions(), p)
	if err == nil || room.ConsumePresentedRoomInstructions(result.PresentedRoomInstructions) || room.PendingRoomInstructions() == nil {
		t.Fatal("failed body consumed")
	}
	// Even a successfully rendered explicit whole body is pending until the
	// adapter reports output success. Simulated failed transport omits consume.
	p.EncodedSize = policyFrame
	result, err = connectorchat.RenderRoomInstructions(*room.PendingRoomInstructions(), p)
	if err != nil || !result.Oversized || room.PendingRoomInstructions() == nil {
		t.Fatalf("whole read=%+v %v", result, err)
	}
	if !room.ConsumePresentedRoomInstructions(result.PresentedRoomInstructions) {
		t.Fatal("whole oversized success not consumed")
	}
}

func TestRoomPolicyBootstrapSnapshotConsistencyAndReconnect(t *testing.T) {
	room := testRoom((&recordingClient{}).client())
	response := connectorchat.BootstrapResponse{SessionHandle: "new_handle", RoomInstructions: roomPolicyFixture(1, "bootstrap")}
	response.Member.ID, response.Member.AuthorityEpoch = "mem_test", 1
	snapshot := policySnapshot(2, "newer snapshot")
	if err := room.commitSession((&recordingClient{}).client(), response, snapshot, room.currentSession()); err != nil {
		t.Fatal(err)
	}
	if got := room.CurrentRoomInstructions(); got.Revision != 2 || got.Text != "newer snapshot" || room.PendingRoomInstructions() == nil {
		t.Fatalf("committed=%+v", got)
	}
	selected := room.PendingRoomInstructions()
	response.RoomInstructions = roomPolicyFixture(3, "newer bootstrap")
	if err := room.commitSession((&recordingClient{}).client(), response, policySnapshot(2, "newer snapshot"), room.currentSession()); err != nil {
		t.Fatal(err)
	}
	if room.ConsumePresentedRoomInstructions(selected) || room.CurrentRoomInstructions().Revision != 3 {
		t.Fatal("reconnect lost newer bootstrap/pending")
	}
	response.RoomInstructions = roomPolicyFixture(4, "wrong room")
	response.RoomInstructions.RoomID = "prj_00000000000000000000000004"
	if err := room.commitSession((&recordingClient{}).client(), response, policySnapshot(4, "correct room"), room.currentSession()); err == nil {
		t.Fatal("bootstrap/snapshot room mismatch accepted")
	}
	if room.CurrentRoomInstructions().Revision != 3 {
		t.Fatal("bad bootstrap changed policy")
	}
	response.RoomInstructions = nil
	if err := room.commitSession((&recordingClient{}).client(), response, snapshot, room.currentSession()); err == nil {
		t.Fatal("missing policy accepted")
	}
}

func TestRoomPolicyReadFollowsIntentAndIgnoresStaleGeneration(t *testing.T) {
	var room *Room
	calls := 0
	stale := false
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.Path != "/v1/room/instructions" || request.Header.Get("Authorization") != "TeamupSession ses_test" {
			t.Errorf("read=%s %s %v", request.Method, request.URL.Path, request.Header)
		}
		want := connectorchat.IntentUse
		if calls == 2 {
			want = connectorchat.IntentPassive
		}
		if request.Header.Get(connectorchat.IntentHeader) != want {
			t.Errorf("intent=%q", request.Header.Get(connectorchat.IntentHeader))
		}
		if _, ok := request.Context().Deadline(); !ok {
			t.Error("GET is unbounded")
		}
		if stale {
			room.mu.Lock()
			room.session.generation++
			room.mu.Unlock()
		}
		return responseWith(200, roomPolicyFixtureJSON), nil
	})})
	for _, ctx := range []context.Context{context.Background(), connectorchat.Passive(context.Background())} {
		read, err := room.ReadRoomInstructions(ctx)
		if err != nil || read.Instructions.Revision != 1 || room.PendingRoomInstructions() == nil {
			t.Fatalf("read=%+v %v", read, err)
		}
	}
	if calls != 2 {
		t.Fatalf("extra fetches=%d", calls)
	}
	if err := room.applyContext(policySnapshot(3, "newer"), 1); err != nil {
		t.Fatal(err)
	}
	older, err := room.ReadRoomInstructions(context.Background())
	if err != nil || older.Instructions.Revision != 1 || room.ConsumePresentedRoomInstructions(older) || room.CurrentRoomInstructions().Revision != 3 {
		t.Fatalf("older explicit read lost concurrent current: %+v %v", older, err)
	}
	stale = true
	if read, err := room.ReadRoomInstructions(context.Background()); err == nil || read != nil {
		t.Fatal("old-generation GET accepted")
	}
	if room.CurrentRoomInstructions().Revision != 3 || room.PendingRoomInstructions() == nil {
		t.Fatal("late GET changed state")
	}
}

func TestRoomPolicyEventRefreshIsPassiveAndHasNoWakeEffects(t *testing.T) {
	calls := 0
	var room *Room
	stale := false
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.Path != "/v1/snapshot" || request.Header.Get(connectorchat.IntentHeader) != connectorchat.IntentPassive {
			t.Errorf("event side effect=%s %s %v", request.Method, request.URL.Path, request.Header)
		}
		if _, ok := request.Context().Deadline(); !ok {
			t.Error("event refetch is unbounded")
		}
		if stale {
			room.mu.Lock()
			room.session.generation++
			room.mu.Unlock()
		}
		body, _ := json.Marshal(policySnapshot(2, ""))
		return responseWith(200, string(body)), nil
	})})
	room.connectSession = func(context.Context, Options) (*http.Client, error) {
		t.Fatal("event triggered Ensure/connect")
		return nil, nil
	}
	source := room.currentSession()
	if err := room.observeEvent(context.Background(), source, serverEvent{id: "42", kind: "durable.event", data: `{"event_type":"room.instructions.updated"}`}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || room.CurrentRoomInstructions().Revision != 2 || room.PendingRoomInstructions().Instructions.Text != "" || room.eventCursor != 42 {
		t.Fatal("event did not refetch current clear")
	}
	if room.normalWake != nil || room.priorityWake != nil || len(room.PendingInstructionUpdates()) != 0 {
		t.Fatal("policy event fabricated mailbox/channel updates")
	}
	stale = true
	if err := room.observeEvent(context.Background(), source, serverEvent{id: "43", kind: "durable.event", data: `{"event_type":"room.instructions.updated"}`}); err != nil {
		t.Fatal(err)
	}
	if room.eventCursor != 42 {
		t.Fatal("old session advanced cursor")
	}
	if err := room.observeEvent(context.Background(), source, serverEvent{id: "44", kind: "durable.event", data: `{"event_type":"room.instructions.updated"}`}); err != nil || calls != 2 {
		t.Fatal("stale event caused another request")
	}
}

func TestRoomPolicyJoinRetainsBodyWithoutFetchAndRejectsWrongContext(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	body := `{"room_instructions":` + roomPolicyFixtureJSON + `,"outcome":"enrolled","replayed":false,"member":{"id":"mem_joined","authority_epoch":1},"enrollment_revision":1}`
	server := &fakeServer{answer: func(request *http.Request, _ string) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		if request.URL.Path != "/v1/sessions/agent:join" {
			t.Error("join caused another fetch")
		}
		return responseWith(200, body), nil
	}}
	useConnect(t, func(context.Context, Options) (*http.Client, error) { return server.client(), nil })
	options := testOptions()
	options.ExpectedRoomID = roomPolicyFixtureID
	joined, err := Enroll(context.Background(), options, "policy-join")
	if err != nil || joined.RoomInstructions == nil || joined.RoomInstructions.Text != "base policy" || requests != 1 {
		t.Fatalf("join=%+v %v requests=%d", joined, err, requests)
	}
	for _, bad := range []string{
		`{"outcome":"enrolled","replayed":true,"member":{"id":"mem_joined","authority_epoch":1},"enrollment_revision":1}`,
		`{"room_instructions":null,"outcome":"enrolled","replayed":true,"member":{"id":"mem_joined","authority_epoch":1},"enrollment_revision":1}`,
		`{"room_instructions":` + roomPolicyFixtureJSON + `,"outcome":"managed_owned","replayed":true,"member":{"id":"mem_joined","authority_epoch":1},"enrollment_revision":1}`,
		strings.Replace(body, roomPolicyFixtureID, "prj_00000000000000000000000004", 1),
	} {
		body = bad
		if _, err := Enroll(context.Background(), options, "policy-join"); err == nil {
			t.Fatal("bad join policy accepted")
		}
	}
}

func TestRoomPolicyReadFailuresStayBoundedAndPending(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"missing field", 200, `{"room_id":"prj_00000000000000000000000000","text":"missing metadata","revision":1}`},
		{"wrong room", 200, strings.Replace(roomPolicyFixtureJSON, roomPolicyFixtureID, "prj_00000000000000000000000004", 1)},
		{"forbidden", 403, `{"error":{"code":"forbidden"}}`},
		{"missing", 404, `{"error":{"code":"not_found"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			room := testRoom(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return responseWith(test.status, test.body), nil })})
			if err := room.applyContext(policySnapshot(3, "pending"), 1); err != nil {
				t.Fatal(err)
			}
			if value, err := room.ReadRoomInstructions(context.Background()); err == nil || value != nil {
				t.Fatal("bad response became current policy")
			}
			if calls != 1 || room.PendingRoomInstructions().Instructions.Revision != 3 {
				t.Fatal("failed GET retried/consumed pending")
			}
		})
	}
	room := testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		deadline, ok := request.Context().Deadline()
		if !ok || time.Until(deadline) > time.Second {
			t.Fatal("GET lacks configured short timeout")
		}
		<-request.Context().Done()
		return nil, request.Context().Err()
	})})
	room.options.RequestTimeout = 15 * time.Millisecond
	if _, err := room.ReadRoomInstructions(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbounded read=%v", err)
	}
}

func TestRoomPolicyOrdinarySnapshotResyncsWithoutAnotherRequest(t *testing.T) {
	calls := 0
	var room *Room
	room = testRoom(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.URL.Path != "/v1/snapshot" || request.Method != http.MethodGet {
			t.Error("snapshot issued another request")
		}
		if calls == 2 {
			room.mu.Lock()
			room.session.generation++
			room.mu.Unlock()
		}
		body, _ := json.Marshal(policySnapshot(int64(calls+1), "snapshot policy"))
		return responseWith(200, string(body)), nil
	})})
	room.attachments = "/fixture/files"
	room.attachment.Instructions = []connectorchat.Instruction{{ChannelID: "chn_existing", Revision: 7, Text: "channel unchanged"}}
	snapshot, err := room.Snapshot(context.Background())
	if err != nil || snapshot["room_instructions"] == nil || room.CurrentRoomInstructions().Revision != 2 || room.PendingRoomInstructions() == nil || calls != 1 {
		t.Fatalf("snapshot resync=%v calls=%d", err, calls)
	}
	if len(room.attachment.Instructions) != 1 || room.attachment.Instructions[0].Revision != 7 || len(room.PendingInstructionUpdates()) != 0 {
		t.Fatal("policy snapshot changed channel presentation")
	}
	if _, err := room.Snapshot(context.Background()); !errors.Is(err, errSessionRetired) || room.CurrentRoomInstructions().Revision != 2 {
		t.Fatalf("stale snapshot regressed policy: %v", err)
	}
}
