package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const conversationSendMemory = 10 * time.Minute

type AppCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hint        string `json:"hint"`
	Turn        *bool  `json:"turn"`
}

type ConversationSendResult struct {
	Outcome string  `json:"outcome"`
	Reply   *string `json:"reply"`
}

type conversationSend struct {
	memberID  string
	digest    [sha256.Size]byte
	size      int
	command   *string
	expiresAt time.Time
	pending   *pendingConversationRead
	answer    ConversationAnswer
}

func (a ConversationAnswer) validFor(op string) bool {
	if a.Error != nil {
		if a.Page != nil || a.Commands != nil || a.Sent != nil {
			return false
		}
		if op == "read" {
			return a.Error.Code == "input_invalid" || a.Error.Code == "conversation_unreadable"
		}
		return a.Error.Code == "worker_refused"
	}
	switch op {
	case "read":
		return a.Page != nil && a.Commands == nil && a.Sent == nil
	case "commands":
		return a.Commands != nil && a.Page == nil && a.Sent == nil
	case "send":
		if a.Sent == nil || a.Page != nil || a.Commands != nil {
			return false
		}
		return a.Sent.Outcome == "sent" && a.Sent.Reply == nil ||
			a.Sent.Outcome == "done" && a.Sent.Reply != nil && len(*a.Sent.Reply) <= 65536
	}
	return false
}

func (r *Repository) WorkerAppCommands(ctx context.Context, actor Actor, member string) ([]AppCommand, error) {
	answer, err := r.conversationInput(ctx, actor, ConversationRead{Op: "commands", MemberID: member}, false)
	if err != nil {
		return nil, err
	}
	return *answer.Commands, nil
}

func (r *Repository) SendWorkerConversation(ctx context.Context, actor Actor, member, key, text string, invalid bool) (ConversationSendResult, error) {
	answer, err := r.conversationInput(ctx, actor, ConversationRead{Op: "send", MemberID: member, SendKey: key, Text: text}, invalid)
	if err != nil {
		return ConversationSendResult{}, err
	}
	return *answer.Sent, nil
}

func (r *Repository) conversationInput(ctx context.Context, actor Actor, read ConversationRead, invalid bool) (ConversationAnswer, error) {
	r.mu.Lock()
	p, answer, err := r.beginConversationInputLocked(ctx, actor, read, invalid)
	r.mu.Unlock()
	if p == nil {
		return answer, err
	}
	select {
	case <-ctx.Done():
		return ConversationAnswer{}, ctx.Err()
	case <-p.done:
		return p.answer, p.err
	}
}

func (r *Repository) beginConversationInputLocked(ctx context.Context, actor Actor, read ConversationRead, invalid bool) (*pendingConversationRead, ConversationAnswer, error) {
	var empty ConversationAnswer
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, empty, err
	}
	defer tx.Rollback()
	if err := r.authorizeRoomAdmin(ctx, tx, actor, true); err != nil {
		return nil, empty, workerError(403, "forbidden", "Only the room operator can message a worker directly.")
	}
	member, hostID, err := workerViewTargetTx(ctx, tx, read.MemberID)
	if err != nil {
		return nil, empty, err
	}
	var send *conversationSend
	if read.Op == "send" {
		if invalid || validateIdempotencyKey(read.SendKey) != nil || read.Text == "" || !utf8.ValidString(read.Text) {
			return nil, empty, workerError(400, "input_invalid", "An Idempotency-Key and message text are required.")
		}
		if err := r.checkMessageSize(int64(len(read.Text))); err != nil {
			return nil, empty, err
		}
		r.expireConversationReadsLocked()
		digest := sha256.Sum256([]byte(read.Text))
		send = r.conversationSends[read.SendKey]
		if send != nil {
			if send.memberID != read.MemberID || send.digest != digest {
				return nil, empty, workerError(409, "idempotency_conflict", "Idempotency key conflicts with an earlier request.")
			}
			if send.answer.Error != nil || send.answer.Sent != nil {
				return nil, send.answer, conversationInputError(send.answer)
			}
		} else {
			send = &conversationSend{memberID: read.MemberID, digest: digest, size: len(read.Text)}
			if line, ok := strings.CutPrefix(read.Text, "/"); ok {
				name, _, _ := strings.Cut(line, " ")
				if name != "" {
					name = strings.Clone(name)
					send.command = &name
				}
			}
		}
	}
	worker, err := projectWorker(ctx, tx, read.MemberID, r.clock.Now())
	if err != nil {
		return nil, empty, err
	}
	if worker == nil || worker.State != "running" {
		return nil, empty, workerError(409, "worker_not_running", member.DisplayName+" isn't running. Start it to send it a message.")
	}
	sessionID, err := r.liveWorkerHostSessionTx(ctx, tx, hostID)
	if err != nil {
		return nil, empty, err
	}
	if sessionID == "" {
		return nil, empty, workerError(409, "host_not_connected", fmt.Sprintf("The machine running %s isn't connected.", member.DisplayName))
	}
	p, err := r.enqueueConversationLocked(read, hostID, sessionID, member.DisplayName, send)
	if err == nil && send != nil {
		if r.conversationSends == nil {
			r.conversationSends = make(map[string]*conversationSend)
		}
		r.conversationSends[read.SendKey] = send
	}
	return p, empty, err
}

func (r *Repository) expireConversationSendsLocked(now time.Time) {
	for key, send := range r.conversationSends {
		if send.pending == nil && !send.expiresAt.IsZero() && !now.Before(send.expiresAt) {
			delete(r.conversationSends, key)
		}
	}
	for id, late := range r.lateConversationSends {
		if r.conversationSends[late.read.SendKey] != late.send {
			delete(r.lateConversationSends, id)
		}
	}
}

func conversationInputError(answer ConversationAnswer) error {
	if answer.Error != nil {
		return workerError(422, "worker_refused", answer.Error.Text)
	}
	return nil
}

func (r *Repository) finishConversationInputLocked(ctx context.Context, tx *sql.Tx, p *pendingConversationRead, answer ConversationAnswer) error {
	if p.send == nil {
		p.answer = answer
		r.finishConversationReadLocked(p, ConversationPage{}, conversationInputError(answer))
		return nil
	}
	outcome := "refused"
	if answer.Sent != nil {
		outcome = answer.Sent.Outcome
	}
	summary, err := json.Marshal(struct {
		Bytes   int     `json:"bytes"`
		Command *string `json:"command"`
	}{p.send.size, p.send.command})
	if err != nil {
		return err
	}
	if err := r.appendActivityDetails(ctx, tx, Actor{Role: "operator"}, "worker.conversation_send", "member", p.read.MemberID, outcome, string(summary)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	send := p.send
	send.answer, send.expiresAt = answer, r.clock.Now().Add(conversationSendMemory)
	for _, pending := range r.conversationReads {
		if pending.send == send {
			pending.answer = answer
			r.finishConversationReadLocked(pending, ConversationPage{}, conversationInputError(answer))
		}
	}
	for id, late := range r.lateConversationSends {
		if late.send == send {
			delete(r.lateConversationSends, id)
		}
	}
	return nil
}
