package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func codexTestPolicy(revision int64, text string) *connectorchat.RoomInstructions {
	role := "system"
	stamp := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	p := &connectorchat.RoomInstructions{RoomID: "prj_00000000000000000000000004", Revision: revision, Text: text}
	if revision > 0 {
		p.AuthorRole, p.UpdatedAt = &role, &stamp
	}
	return p
}

type policyTestRoom struct {
	*routerTestRoom
	policyMu         sync.Mutex
	current, pending *connectorchat.RoomInstructions
	generation       uint64
	reads            int
	readErr          error
	readOverride     *connectorchat.PresentedRoomInstructions
}

func newPolicyTestRoom(text string) *policyTestRoom {
	p := codexTestPolicy(1, text)
	return &policyTestRoom{routerTestRoom: newRouterTestRoom(testThreadID), current: p, pending: p, generation: 1}
}
func (*policyTestRoom) PresentationSettings(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}
func (r *policyTestRoom) edit(p *connectorchat.RoomInstructions) {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	r.current, r.pending = p, p
}
func (r *policyTestRoom) CurrentRoomInstructions() *connectorchat.RoomInstructions {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	p := r.current.Clone()
	return &p
}
func (r *policyTestRoom) SessionGeneration() uint64 {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	return r.generation
}
func (r *policyTestRoom) PendingRoomInstructions() *connectorchat.PresentedRoomInstructions {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	if r.pending == nil {
		return nil
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: r.pending.Clone(), SessionGeneration: r.generation}
}
func (r *policyTestRoom) ConsumePresentedRoomInstructions(p *connectorchat.PresentedRoomInstructions) bool {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	if p == nil || r.pending == nil || p.SessionGeneration != r.generation || !r.pending.Equal(p.Instructions) {
		return false
	}
	r.pending = nil
	return true
}
func (r *policyTestRoom) ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error) {
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	r.reads++
	if r.readErr != nil {
		return nil, r.readErr
	}
	if r.readOverride != nil {
		return r.readOverride.Clone(), nil
	}
	return &connectorchat.PresentedRoomInstructions{Instructions: r.current.Clone(), SessionGeneration: r.generation}, nil
}
func policyMCPClient(t *testing.T, server *mcp.Server, version string) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	s, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := mcp.NewClient(&mcp.Implementation{Name: "policy-test", Version: "1"}, nil).Connect(ctx, b, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); s.Close(); cancel() })
	return c
}
func policyConnector(r *policyTestRoom) *Connector {
	c := newConnector(context.Background(), func(context.Context, string) (Room, error) { return r, nil })
	c.managed = true
	c.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	return c
}
func policyRouter(r *policyTestRoom) *byocRouter {
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) { return r, nil }, nil)
	router.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	return router
}
func TestCodexRoomPolicyMCPProtocolsWholeReadAndOrdinarySuppression(t *testing.T) {
	for _, version := range []string{"2025-06-18", "2026-07-28"} {
		for _, mode := range []string{"managed", "BYOC"} {
			t.Run(mode+"/"+version, func(t *testing.T) {
				r := newPolicyTestRoom("room policy before channels")
				r.updates = []Instruction{{ChannelID: codexMailboxChannel, Revision: 1, Text: "channel policy"}}
				var server *mcp.Server
				if mode == "managed" {
					server = policyConnector(r).NewServer()
				} else {
					router := policyRouter(r)
					routerTestCleanup(t, router)
					server = router.NewServer()
				}
				c := policyMCPClient(t, server, version)
				text := codexMailboxText(t, callCodexMailboxTool(t, c, "status", map[string]any{}))
				if !strings.Contains(text, r.current.Text) || !strings.Contains(text, connectorchat.RoomPolicyGuidance) || strings.Index(text, "# Room instructions") > strings.Index(text, "# Channel instruction updates") {
					t.Fatal(text)
				}
				if strings.Contains(codexMailboxText(t, callCodexMailboxTool(t, c, "status", map[string]any{})), `"room_instructions"`) {
					t.Fatal("unchanged policy repeated")
				}
				read := callCodexMailboxTool(t, c, "read_instructions", map[string]any{"room": true})
				text = codexMailboxText(t, read)
				var value struct {
					Instructions connectorchat.RoomInstructions `json:"room_instructions"`
				}
				if json.Unmarshal([]byte(text), &value) != nil || !value.Instructions.Equal(*r.current) || r.reads != 1 {
					t.Fatal(text)
				}
				data, _ := json.Marshal(read)
				req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{mcp.MetaKeyProtocolVersion: version}}}
				measured, err := connectorchat.MailboxMCPTextSizer(req, codexMCPImplementation())(text)
				if err != nil || measured != len(data) {
					t.Fatalf("actual frame=%d measured=%d err=%v", len(data), measured, err)
				}
			})
		}
	}
}
func TestCodexRoomPolicyWithheldFailureOversizedReadAndClear(t *testing.T) {
	r := newPolicyTestRoom(strings.Repeat("<>&\x00", 16384))
	c := policyConnector(r)
	client := policyMCPClient(t, c.NewServer(), "2026-07-28")
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{}))
	if !strings.Contains(text, `{"room":true}`) || strings.Contains(text, r.current.Text) || r.PendingRoomInstructions() == nil {
		t.Fatal("withheld policy lost", text)
	}
	r.readErr = errors.New("bounded read failed")
	failed, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_instructions", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"room": true}})
	if err != nil || !failed.IsError || r.PendingRoomInstructions() == nil {
		t.Fatal("failed read consumed policy")
	}
	r.readErr = nil
	read := codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
	if !strings.HasPrefix(read, "[oversized result:") || r.PendingRoomInstructions() != nil {
		t.Fatal("whole read did not consume")
	}
	_, raw, _ := strings.Cut(read, "\n")
	var body struct {
		Policy connectorchat.RoomInstructions `json:"room_instructions"`
	}
	if json.Unmarshal([]byte(raw), &body) != nil || body.Policy.Text != r.current.Text {
		t.Fatal("oversized body changed")
	}
	r.edit(codexTestPolicy(2, ""))
	clear := codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{}))
	if !strings.Contains(clear, `"text":""`) || !strings.Contains(clear, connectorchat.RoomPolicyGuidance) {
		t.Fatal(clear)
	}
}
func TestCodexRoomPolicyExplicitOlderReadAndStaleGeneration(t *testing.T) {
	for _, mode := range []string{"managed", "BYOC"} {
		t.Run(mode, func(t *testing.T) {
			r := newPolicyTestRoom("new policy")
			r.edit(codexTestPolicy(3, "new policy"))
			r.readOverride = &connectorchat.PresentedRoomInstructions{Instructions: *codexTestPolicy(2, "older actual"), SessionGeneration: 1}
			var server *mcp.Server
			if mode == "managed" {
				server = policyConnector(r).NewServer()
			} else {
				router := policyRouter(r)
				routerTestCleanup(t, router)
				server = router.NewServer()
			}
			client := policyMCPClient(t, server, "2025-06-18")
			text := codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
			if !strings.Contains(text, "older actual") || strings.Contains(text, "new policy") || r.PendingRoomInstructions() == nil {
				t.Fatal(text)
			}
			text = codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{}))
			if !strings.Contains(text, "new policy") {
				t.Fatal(text)
			}
			r.edit(codexTestPolicy(4, "next generation"))
			r.policyMu.Lock()
			r.generation = 2
			r.readOverride = &connectorchat.PresentedRoomInstructions{Instructions: r.current.Clone(), SessionGeneration: 1}
			r.policyMu.Unlock()
			callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true})
			if r.PendingRoomInstructions() == nil {
				t.Fatal("stale generation consumed")
			}
		})
	}
}
func TestCodexRoomPolicyInvalidSelectorDoesNotAcquire(t *testing.T) {
	calls := 0
	c := newConnector(context.Background(), func(context.Context, string) (Room, error) { calls++; return nil, errors.New("must not acquire") })
	client := policyMCPClient(t, c.NewServer(), "2026-07-28")
	for _, args := range []map[string]any{{"room": true, "channel_id": ""}, {"room": true, "revision": nil}, {"room": true, "after_channel_id": ""}} {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "read_instructions", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: args})
		if err != nil || !result.IsError || calls != 0 {
			t.Fatalf("invalid read acquired: %v %+v calls=%d", err, result, calls)
		}
	}
}
func TestCodexRoomPolicyJoinWholeReceiptRetryAndRefusals(t *testing.T) {
	r := newPolicyTestRoom(strings.Repeat("<>&\x00", 16384))
	router := policyRouter(r)
	routerTestCleanup(t, router)
	outcome := localroom.JoinEnrolled
	replay := false
	router.enroll = func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: outcome, Replayed: replay, MemberID: r.Attachment().MemberID, AuthorityEpoch: 1, RoomInstructions: r.CurrentRoomInstructions()}, nil
	}
	client := policyMCPClient(t, router.NewServer(), "2026-07-28")
	args := map[string]any{"idempotency_key": "same-key"}
	first := callCodexMailboxTool(t, client, "join", args)
	text := codexMailboxText(t, first)
	if !strings.HasPrefix(text, "[oversized result:") || !strings.Contains(text, connectorchat.RoomPolicyGuidance) || r.reads != 0 {
		t.Fatal("first join lacks full receipt")
	}
	_, raw, _ := strings.Cut(text, "\n")
	var body codexJoinOutput
	if json.Unmarshal([]byte(raw), &body) != nil || !body.RoomInstructions.Equal(*r.current) {
		t.Fatal("join changed returned policy")
	}
	if strings.Contains(codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{})), `"room_instructions"`) {
		t.Fatal("join not consumed")
	}
	replay = true
	r.edit(codexTestPolicy(2, "edited since first join"))
	retry := codexMailboxText(t, callCodexMailboxTool(t, client, "join", args))
	if !strings.Contains(retry, "edited since first join") || !strings.Contains(retry, `"replayed":true`) || r.reads != 0 {
		t.Fatal(retry)
	}
	for _, refusal := range []localroom.JoinOutcome{localroom.JoinDismissed, localroom.JoinRefusedDismissed, localroom.JoinManagedOwned} {
		outcome = refusal
		refused := callCodexMailboxTool(t, client, "join", args)
		data, _ := json.Marshal(refused)
		if strings.Contains(string(data), "room_instructions") || strings.Contains(string(data), "guidance") {
			t.Fatal(string(data))
		}
	}
}
func TestCodexRoomPolicyManagedInitialAttachWholeReceipt(t *testing.T) {
	r := newPolicyTestRoom(strings.Repeat("x", 65536))
	c := policyConnector(r)
	client := policyMCPClient(t, c.NewServer(), "2025-06-18")
	result := callCodexMailboxTool(t, client, "attach", map[string]any{"native_subject": testThreadID, "source": "startup"})
	text := codexMailboxText(t, result)
	if !strings.HasPrefix(text, "[oversized result:") || !strings.Contains(text, r.current.Text) || !strings.Contains(text, connectorchat.RoomPolicyGuidance) || r.PendingRoomInstructions() != nil {
		t.Fatal("attach lost policy")
	}
}

func TestCodexRoomPolicyEditDuringRenderFailureAndConcurrentResults(t *testing.T) {
	for _, mode := range []string{"managed", "BYOC"} {
		t.Run(mode, func(t *testing.T) {
			r := newPolicyTestRoom("old whole policy")
			c := policyConnector(r)
			cache := &instructionCache{}
			cache.activate(r)
			cache.capture(r)
			p := connectorchat.MailboxPresentation{MaxBytes: 8192, EncodedSize: connectorchat.MailboxMCPTextSizer(nil, codexMCPImplementation())}
			base := connectorchat.RenderedMailbox{Text: `{"outcome":"kept"}`, NextAfterSequence: 17, HasMore: true}
			edited := false
			originalSizer := p.EncodedSize
			p.EncodedSize = func(text string) (int, error) {
				if !edited && strings.Contains(text, "# Room instructions") {
					edited = true
					r.edit(codexTestPolicy(2, "new racing policy"))
				}
				return originalSizer(text)
			}
			if mode == "managed" {
				if _, _, err := c.present(r, base, p); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, _, err := cache.present(base, p); err != nil {
					t.Fatal(err)
				}
			}
			if r.PendingRoomInstructions() == nil || r.PendingRoomInstructions().Instructions.Revision != 2 {
				t.Fatal("racing newer edit consumed")
			}
			cache.capture(r)
			p.EncodedSize = func(string) (int, error) { return 0, errors.New("encoder failed") }
			if mode == "managed" {
				if _, _, err := c.present(r, base, p); err == nil {
					t.Fatal("encoder failure hidden")
				}
			} else {
				if _, _, err := cache.present(base, p); err == nil {
					t.Fatal("encoder failure hidden")
				}
				if cache.policyPending == nil {
					t.Fatal("failed cache output consumed")
				}
			}
			if r.PendingRoomInstructions() == nil {
				t.Fatal("failed output consumed")
			}
			var server *mcp.Server
			if mode == "managed" {
				server = c.NewServer()
			} else {
				router := policyRouter(r)
				routerTestCleanup(t, router)
				server = router.NewServer()
			}
			client := policyMCPClient(t, server, "2026-07-28")
			var wg sync.WaitGroup
			results := make(chan *mcp.CallToolResult, 8)
			errs := make(chan error, 8)
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{}})
					results <- result
					errs <- err
				}()
			}
			wg.Wait()
			close(results)
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			count := 0
			for result := range results {
				if result.IsError {
					t.Fatal(result)
				}
				if strings.Contains(codexMailboxText(t, result), "new racing policy") {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("racing policy presented %d times", count)
			}
		})
	}
}

func TestCodexRoomPolicyTransientBorrowCacheAndLateCapture(t *testing.T) {
	p := codexTestPolicy(1, strings.Repeat("x", 65536))
	var rooms []*policyTestRoom
	router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
		r := newPolicyTestRoom(p.Text)
		r.edit(p)
		rooms = append(rooms, r)
		return r, nil
	}, nil)
	router.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	// Occupy push-selection. Each foreground operation receives a fresh pull-only
	// borrow and closes it; promotion is cancelled during owned router cleanup.
	router.selection <- struct{}{}
	routerTestCleanup(t, router)
	client := policyMCPClient(t, router.NewServer(), "2026-07-28")
	cancelPromotion := func() {
		router.mu.Lock()
		promotion := router.promotion
		if promotion != nil {
			promotion.cancel()
		}
		router.mu.Unlock()
		if promotion != nil {
			routerAwait(t, promotion.result.done)
		}
	}
	for range 2 {
		text := codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{}))
		cancelPromotion()
		if !strings.Contains(text, `{"room":true}`) || !strings.Contains(text, `"access":"pull_only"`) {
			t.Fatal(text)
		}
	}
	full := codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
	cancelPromotion()
	if !strings.Contains(full, p.Text) {
		t.Fatal("borrow lost whole policy")
	}
	if strings.Contains(codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{})), `"room_instructions"`) {
		t.Fatal("fresh borrow repeated already presented policy")
	}
	cancelPromotion()
	slot := router.slots[testThreadID]
	if len(rooms) < 4 || slot.cache.policyPending != nil {
		t.Fatal("borrow cache did not retain consumption")
	}
	first := rooms[0]
	first.edit(codexTestPolicy(99, "late retired source"))
	slot.cache.capture(first)
	if slot.cache.policyKnown.Revision != 1 || slot.cache.policyPending != nil {
		t.Fatal("late retirement replaced active source")
	}
}

func TestCodexRoomPolicyReadIsRoomOnlyAndJoinKeepsNewerPending(t *testing.T) {
	for _, mode := range []string{"managed", "BYOC"} {
		t.Run(mode, func(t *testing.T) {
			r := newPolicyTestRoom("current room policy")
			r.updates = []Instruction{{ChannelID: codexMailboxChannel, Revision: 1, Text: "still pending channel"}}
			r.attachment.Instructions = append([]Instruction(nil), r.updates...)
			var server *mcp.Server
			if mode == "managed" {
				server = policyConnector(r).NewServer()
			} else {
				router := policyRouter(r)
				routerTestCleanup(t, router)
				server = router.NewServer()
			}
			client := policyMCPClient(t, server, "2026-07-28")
			text := codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
			if strings.Contains(text, "still pending channel") || len(r.PendingInstructionUpdates()) != 1 {
				t.Fatal("room-only read presented channels")
			}
			if !json.Valid([]byte(text)) {
				t.Fatal("room-only result is not one policy object")
			}
		})
	}
	r := newPolicyTestRoom("new bootstrap policy")
	r.edit(codexTestPolicy(3, "new bootstrap policy"))
	router := policyRouter(r)
	routerTestCleanup(t, router)
	router.enroll = func(context.Context, string, string) (localroom.JoinResult, error) {
		return localroom.JoinResult{Outcome: localroom.JoinEnrolled, AuthorityEpoch: 1, MemberID: r.Attachment().MemberID, RoomInstructions: codexTestPolicy(2, "actual join response")}, nil
	}
	client := policyMCPClient(t, router.NewServer(), "2026-07-28")
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "join", map[string]any{"idempotency_key": "older-actual"}))
	if !strings.Contains(text, "actual join response") || strings.Contains(text, "new bootstrap policy") {
		t.Fatal(text)
	}
	if r.PendingRoomInstructions() == nil {
		t.Fatal("older join consumed newer bootstrap")
	}
	text = codexMailboxText(t, callCodexMailboxTool(t, client, "status", map[string]any{}))
	if !strings.Contains(text, "new bootstrap policy") {
		t.Fatal("join lost newer pending", text)
	}
}

func TestCodexRoomPolicyManagedUninitializedAttach(t *testing.T) {
	r := newPolicyTestRoom("")
	r.edit(codexTestPolicy(0, ""))
	r.policyMu.Lock()
	r.pending = nil
	r.policyMu.Unlock()
	client := policyMCPClient(t, policyConnector(r).NewServer(), "2026-07-28")
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "attach", map[string]any{"native_subject": testThreadID, "source": "startup"}))
	var body attachOutput
	if json.Unmarshal([]byte(text), &body) != nil || body.RoomInstructions == nil || body.RoomInstructions.Revision != 0 || body.Guidance != "" {
		t.Fatal(text)
	}
}

func TestCodexRoomPolicyRealLocalRoomReadUsesOneGETAndActualOlderVersion(t *testing.T) {
	wire := newCodexWire()
	room := testSharedCodexRoom(t, wire)
	policy := codexTestPolicy(2, "actual full GET body")
	policy.RoomID = room.CurrentRoomInstructions().RoomID
	wire.Set("room", "GET", "/v1/room/instructions", codexMailboxReply(t, policy))
	c := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	c.managed = true
	c.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	client := policyMCPClient(t, c.NewServer(), "2026-07-28")
	snapshots := wire.Count("room", "GET", "/v1/snapshot")
	text := codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
	if !strings.Contains(text, policy.Text) || wire.Count("room", "GET", "/v1/room/instructions") != 1 || wire.Count("room", "GET", "/v1/snapshot") != snapshots {
		t.Fatal("explicit read used extra lookup", text)
	}
	if room.PendingRoomInstructions() != nil {
		t.Fatal("actual whole GET not consumed")
	}
	newer := policy.Clone()
	newer.Revision = 3
	newer.Text = "newer snapshot remains pending"
	snapshot := codexMailboxSnapshot()
	snapshot["room_instructions"] = newer
	wire.Set("room", "GET", "/v1/snapshot", codexMailboxReply(t, snapshot))
	if _, err := room.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	text = codexMailboxText(t, callCodexMailboxTool(t, client, "read_instructions", map[string]any{"room": true}))
	if !strings.Contains(text, policy.Text) || strings.Contains(text, newer.Text) || room.PendingRoomInstructions() == nil || room.PendingRoomInstructions().Instructions.Revision != 3 {
		t.Fatal("older HTTP response relabelled or consumed newer policy", text)
	}
}

func TestCodexAttachUsesTheCommittedRoomSnapshot(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(map[bool]string{false: "unreadable", true: "invalid"}[invalid], func(t *testing.T) {
			settingsRead := func(context.Context) (settings.Settings, error) {
				if invalid {
					p := settings.Defaults()
					p.MaxToolResultBytes = 0
					return p, nil
				}
				return settings.Settings{}, errors.New("unreadable settings")
			}
			effects := 0
			router := newBYOCRouter(context.Background(), nil, nil, func(context.Context, string, string) (localroom.JoinResult, error) {
				effects++
				return localroom.JoinResult{}, nil
			})
			router.settings = settingsRead
			routerTestCleanup(t, router)
			if _, _, err := router.join(context.Background(), routerRequest(testThreadID), connectorchat.JoinRequest{IdempotencyKey: "preflight"}); err == nil || effects != 0 {
				t.Fatalf("join effects=%d err=%v", effects, err)
			}
			c := newConnector(context.Background(), func(context.Context, string) (Room, error) { effects++; return newPolicyTestRoom("must not bind"), nil })
			c.managed = true
			c.settings = settingsRead
			if _, _, err := c.attach(context.Background(), routerRequest(testThreadID), attachInput{NativeSubject: testThreadID, Source: "startup"}); err != nil || effects != 1 {
				t.Fatalf("attach effects=%d err=%v", effects, err)
			}
		})
	}
}

// A closed room is not kept by its thread's idle state: the cache lets go of the
// room it was reading policy from, and only of that room (R-5).
func TestInstructionCacheReleasesOnlyTheRoomItReads(t *testing.T) {
	first, second := newPolicyTestRoom("one"), newPolicyTestRoom("two")
	cache := &instructionCache{}
	cache.activate(first)
	cache.release(second)
	if cache.policySource == nil {
		t.Fatal("releasing another room dropped the source")
	}
	cache.release(first)
	if cache.policySource != nil {
		t.Fatal("the cache still holds the closed room")
	}
}

// After a thread's attachment is retired by another thread's call, the idle
// thread's cache no longer holds its closed room.
func TestRouterRetiredThreadKeepsNoClosedRoom(t *testing.T) {
	rooms := map[string]*policyTestRoom{}
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		room := newPolicyTestRoom("policy")
		room.routerTestRoom = newRouterTestRoom(subject)
		rooms[subject] = room
		return room, nil
	}, nil)
	routerTestCleanup(t, router)
	thread := func(n int) string { return fmt.Sprintf("%08x-e89b-12d3-a456-426614174000", n+1) }
	for n := 0; n < 2; n++ {
		if _, _, err := router.status(context.Background(), routerRequest(thread(n)), statusInput{}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		router.mu.Lock()
		slot := router.slots[thread(0)]
		router.mu.Unlock()
		slot.cache.mu.Lock()
		held := slot.cache.policySource != nil
		slot.cache.mu.Unlock()
		if !held {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the idle thread's cache still holds its closed room")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
