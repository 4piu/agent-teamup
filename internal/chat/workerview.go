package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// workerRunningBusy is the sole room-side busy predicate.
func workerRunningBusy(w *Worker) bool {
	return w != nil && w.State == "running" && w.SubState != nil && *w.SubState == "busy"
}

// WorkerActivity is an ephemeral display value, separate from the durable report.
type WorkerActivity struct {
	Text  string    `json:"text"`
	Since time.Time `json:"since"`
}
type workerActivityRecord struct {
	activity          WorkerActivity
	hostID, sessionID string
}

type ConversationQuery struct {
	Before, After       string
	Both, Invalid       bool
	BeforeSet, AfterSet bool
}

type ConversationRead struct {
	ReadID              string `json:"read_id"`
	MemberID            string `json:"member_id"`
	Op                  string `json:"op"`
	Text                string `json:"text,omitempty"`
	SendKey             string `json:"send_key,omitempty"`
	Before              string `json:"before,omitempty"`
	After               string `json:"after,omitempty"`
	BeforeSet, AfterSet bool   `json:"-"`
}

func (r ConversationRead) MarshalJSON() ([]byte, error) {
	value := map[string]any{"read_id": r.ReadID, "member_id": r.MemberID, "op": r.Op}
	if r.Op == "send" {
		value["text"], value["send_key"] = r.Text, r.SendKey
	}
	if r.BeforeSet || r.Before != "" {
		value["before"] = r.Before
	}
	if r.AfterSet || r.After != "" {
		value["after"] = r.After
	}
	return json.Marshal(value)
}

type ConversationPage struct {
	Conversation string             `json:"conversation"`
	Items        []ConversationItem `json:"items"`
	Older        *string            `json:"older"`
	Newer        string             `json:"newer"`
	Replaced     bool               `json:"replaced"`
}
type ConversationItem struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Text      string            `json:"text,omitempty"`
	TextBytes int               `json:"text_bytes,omitempty"`
	At        *time.Time        `json:"at"`
	Tool      *ConversationTool `json:"tool,omitempty"`
}
type ConversationTool struct {
	Name        string `json:"name"`
	Summary     string `json:"summary"`
	Status      string `json:"status"`
	Input       string `json:"input"`
	Output      string `json:"output"`
	InputBytes  int    `json:"input_bytes"`
	OutputBytes int    `json:"output_bytes"`
}
type ConversationAnswer struct {
	Page     *ConversationPage       `json:"page,omitempty"`
	Commands *[]AppCommand           `json:"commands,omitempty"`
	Sent     *ConversationSendResult `json:"sent,omitempty"`
	Error    *ConversationReadError  `json:"error,omitempty"`
}
type ConversationReadError struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

type pendingConversationRead struct {
	expiresAt               time.Time
	read                    ConversationRead
	hostID, sessionID, name string
	handed                  bool
	done                    chan struct{}
	page                    ConversationPage
	answer                  ConversationAnswer
	send                    *conversationSend
	err                     error
	timer                   LiveTimer
}

// workerViewTargetTx resolves ownership even before the first worker report.
func workerViewTargetTx(ctx context.Context, tx *sql.Tx, memberID string) (Member, string, error) {
	member, err := getMemberTx(ctx, tx, memberID, "")
	if errors.Is(err, ErrNotFound) || err == nil && (member.Kind != MemberAgent || member.Membership != MemberActive) {
		return Member{}, "", workerError(404, "not_found", "No such worker.")
	}
	if err != nil {
		return Member{}, "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT control_mode FROM agent_members WHERE member_id=?`, memberID).Scan(&member.ControlMode); err != nil {
		return Member{}, "", err
	}
	if member.ControlMode != "managed" {
		return Member{}, "", workerError(404, "not_found", "No such worker.")
	}
	var hostID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT host_id FROM worker_reports WHERE member_id=?),
 (SELECT target_host_id FROM worker_commands WHERE member_id=? AND kind IN ('create','add_existing') ORDER BY created_at_us,command_id LIMIT 1))`, memberID, memberID).Scan(&hostID)
	return member, hostID.String, err
}

func (r *Repository) PutWorkerActivity(ctx context.Context, actor Actor, host HostRef, memberID string, text *string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
		return err
	}
	_, owner, err := workerViewTargetTx(ctx, tx, memberID)
	if err != nil {
		return err
	}
	if owner != host.HostID {
		return workerError(404, "not_found", "No such worker.")
	}
	if text != nil && (!utf8.ValidString(*text) || utf8.RuneCountInString(*text) < 1 || utf8.RuneCountInString(*text) > 120) {
		return workerError(400, "input_invalid", "text is invalid")
	}
	if text != nil {
		worker, err := projectWorker(ctx, tx, memberID, r.clock.Now())
		if err != nil {
			return err
		}
		if !workerRunningBusy(worker) {
			return nil
		}
	}
	r.live.mu.Lock()
	defer r.live.mu.Unlock()
	if text == nil {
		delete(r.live.workerActivities, memberID)
	} else {
		r.live.workerActivities[memberID] = workerActivityRecord{WorkerActivity{*text, r.clock.Now().UTC()}, host.HostID, actor.SessionID}
	}
	projection := r.live.memberProjectionLocked(memberID)
	r.live.emitLocked(LiveEvent{Kind: "live.member", Member: &projection})
	return nil
}

func (hub *liveHub) projectWorkerLiveDetailsLocked(member *Member) {
	if member.Worker == nil {
		return
	}
	worker := *member.Worker
	worker.Activity = nil
	if record, ok := hub.workerActivities[member.ID]; ok && member.Membership == MemberActive && member.ControlMode == "managed" && worker.HostID == record.hostID {
		activity := record.activity
		worker.Activity = &activity
	}
	worker.ReasonDetail = nil
	if record, ok := hub.workerFailureDetails[member.ID]; ok && member.Membership == MemberActive && worker.HostID == record.hostID {
		worker.ReasonDetail = &record.text
	}
	member.Worker = &worker
}

func (r *Repository) ensureConversationRelayLocked() {
	if r.conversationReads == nil {
		r.conversationReads = make(map[string]*pendingConversationRead)
	}
	if r.conversationWake == nil {
		r.conversationWake = make(chan struct{})
	}
}
func (r *Repository) wakeConversationHostsLocked() {
	r.ensureConversationRelayLocked()
	close(r.conversationWake)
	r.conversationWake = make(chan struct{})
}
func (r *Repository) expireConversationReadsLocked() {
	now := r.clock.Now()
	r.expireConversationSendsLocked(now)
	for _, p := range r.conversationReads {
		if !now.Before(p.expiresAt) {
			r.timeoutConversationReadLocked(p)
		}
	}
}
func (r *Repository) timeoutConversationReadLocked(p *pendingConversationRead) {
	if r.conversationReads[p.read.ReadID] != p {
		return
	}
	if p.send != nil {
		p.send.expiresAt = r.clock.Now().Add(conversationSendMemory)
	}
	if p.send != nil && p.handed {
		if r.lateConversationSends == nil {
			r.lateConversationSends = make(map[string]*pendingConversationRead)
		}
		r.lateConversationSends[p.read.ReadID] = p
	}
	r.finishConversationReadLocked(p, ConversationPage{}, workerError(504, "host_no_answer", fmt.Sprintf("%s's machine didn't answer in time. Try again.", p.name)))
}
func (r *Repository) finishConversationReadLocked(pending *pendingConversationRead, page ConversationPage, err error) {
	if r.conversationReads[pending.read.ReadID] != pending {
		return
	}
	delete(r.conversationReads, pending.read.ReadID)
	if pending.timer != nil {
		pending.timer.Stop()
	}
	if pending.send != nil && pending.send.pending == pending {
		pending.send.pending = nil
		if pending.send.expiresAt.IsZero() {
			pending.send.expiresAt = r.clock.Now().Add(conversationSendMemory)
		}
	}
	pending.page, pending.err = page, err
	close(pending.done)
}

// ReadWorkerConversation joins identical waiting reads. Cancelling a caller
// leaves its host read alive until its answer or the fixed ten-second deadline.
func (r *Repository) ReadWorkerConversation(ctx context.Context, actor Actor, memberID string, query ConversationQuery) (ConversationPage, error) {
	r.mu.Lock()
	pending, err := r.beginConversationReadLocked(ctx, actor, memberID, query)
	r.mu.Unlock()
	if err != nil {
		return ConversationPage{}, err
	}
	select {
	case <-ctx.Done():
		return ConversationPage{}, ctx.Err()
	case <-pending.done:
		return pending.page, pending.err
	}
}
func (r *Repository) beginConversationReadLocked(ctx context.Context, actor Actor, memberID string, query ConversationQuery) (*pendingConversationRead, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
		return nil, workerError(403, "forbidden", "Only the room operator can read a worker's conversation.")
	}
	member, hostID, err := workerViewTargetTx(ctx, tx, memberID)
	if err != nil {
		return nil, err
	}
	before, after := query.Before, query.After
	beforeSet, afterSet := query.BeforeSet || before != "", query.AfterSet || after != ""
	if query.Both || beforeSet && afterSet {
		return nil, workerError(400, "input_invalid", "Use before or after, not both.")
	}
	if query.Invalid || len(before) > 256 || len(after) > 256 || !utf8.ValidString(before+after) {
		return nil, workerError(400, "input_invalid", "cursor is invalid")
	}
	sessionID, err := r.liveWorkerHostSessionTx(ctx, tx, hostID)
	if err != nil {
		return nil, err
	}
	if sessionID == "" {
		return nil, workerError(409, "host_not_connected", fmt.Sprintf("The machine running %s isn't connected.", member.DisplayName))
	}
	read := ConversationRead{Op: "read", MemberID: memberID, Before: before, After: after, BeforeSet: beforeSet, AfterSet: afterSet}
	return r.enqueueConversationLocked(read, hostID, sessionID, member.DisplayName, nil)
}

func (r *Repository) enqueueConversationLocked(read ConversationRead, hostID, sessionID, name string, send *conversationSend) (*pendingConversationRead, error) {
	r.ensureConversationRelayLocked()
	r.expireConversationReadsLocked()
	for _, pending := range r.conversationReads {
		if pending.read.Op == read.Op && pending.sessionID == sessionID &&
			pending.read.MemberID == read.MemberID && pending.read.SendKey == read.SendKey &&
			pending.read.Before == read.Before && pending.read.After == read.After &&
			pending.read.BeforeSet == read.BeforeSet && pending.read.AfterSet == read.AfterSet {
			return pending, nil
		}
	}
	if len(r.conversationReads) >= 16 {
		return nil, workerError(429, "too_many_reads", "Too many conversation reads at once. Try again.")
	}
	id, err := r.generateID("req")
	if err != nil {
		return nil, err
	}
	read.ReadID = id
	pending := &pendingConversationRead{read: read, hostID: hostID, sessionID: sessionID, name: name, send: send, done: make(chan struct{}), expiresAt: r.clock.Now().Add(10 * time.Second)}
	r.conversationReads[id] = pending
	if send != nil {
		send.pending = pending
	}
	pending.timer = r.live.config.AfterFunc(10*time.Second, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.timeoutConversationReadLocked(pending)
	})
	r.wakeConversationHostsLocked()
	return pending, nil
}

func (r *Repository) PollConversationReads(ctx context.Context, actor Actor, host HostRef) ([]ConversationRead, error) {
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	for {
		r.mu.Lock()
		reads, wake, err := r.takeConversationReadsLocked(ctx, actor, host)
		r.mu.Unlock()
		if err != nil || len(reads) > 0 {
			return reads, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return []ConversationRead{}, nil
		case <-wake:
		}
	}
}
func (r *Repository) takeConversationReadsLocked(ctx context.Context, actor Actor, host HostRef) ([]ConversationRead, <-chan struct{}, error) {
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
		return nil, nil, err
	}
	r.ensureConversationRelayLocked()
	r.expireConversationReadsLocked()
	reads := make([]ConversationRead, 0)
	for _, p := range r.conversationReads {
		if p.hostID == host.HostID && p.sessionID == actor.SessionID && !p.handed {
			p.handed = true
			reads = append(reads, p.read)
			p.read.Text = ""
		}
	}
	return reads, r.conversationWake, nil
}
func (r *Repository) AnswerConversationRead(ctx context.Context, actor Actor, host HostRef, readID string, answer ConversationAnswer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
		return err
	}
	r.expireConversationReadsLocked()
	p := r.conversationReads[readID]
	if p == nil {
		p = r.lateConversationSends[readID]
	}
	if p == nil || p.hostID != host.HostID || p.sessionID != actor.SessionID || !p.handed {
		return workerError(404, "not_found", "No such conversation read.")
	}
	if !answer.validFor(p.read.Op) {
		return workerError(400, "input_invalid", "body is invalid")
	}
	if p.read.Op != "read" {
		return r.finishConversationInputLocked(ctx, tx, p, answer)
	}
	if answer.Error != nil {
		if answer.Error.Code == "input_invalid" {
			r.finishConversationReadLocked(p, ConversationPage{}, workerError(400, "input_invalid", "cursor is invalid"))
		} else {
			r.finishConversationReadLocked(p, ConversationPage{}, workerError(422, "conversation_unreadable", answer.Error.Text))
		}
	} else {
		r.finishConversationReadLocked(p, *answer.Page, nil)
	}
	return nil
}

// Called under r.mu by the existing host-session-end hook. Session bindings
// protect a replacement session's activity and reads from a late old callback.
func (r *Repository) endWorkerViewHostSessionLocked(hostID, sessionID string) {
	r.live.mu.Lock()
	changed := make(map[string]bool)
	for memberID, record := range r.live.workerActivities {
		if record.hostID == hostID && record.sessionID == sessionID {
			delete(r.live.workerActivities, memberID)
			changed[memberID] = true
		}
	}
	for memberID, record := range r.live.workerFailureDetails {
		if record.hostID == hostID && record.sessionID == sessionID {
			delete(r.live.workerFailureDetails, memberID)
			changed[memberID] = true
		}
	}
	for memberID := range changed {
		member := r.live.memberProjectionLocked(memberID)
		r.live.emitLocked(LiveEvent{Kind: "live.member", Member: &member})
	}
	r.live.mu.Unlock()
	for _, p := range r.conversationReads {
		if p.hostID == hostID && p.sessionID == sessionID {
			r.finishConversationReadLocked(p, ConversationPage{}, workerError(409, "host_not_connected", fmt.Sprintf("The machine running %s isn't connected.", p.name)))
		}
	}
	r.wakeConversationHostsLocked()
}
