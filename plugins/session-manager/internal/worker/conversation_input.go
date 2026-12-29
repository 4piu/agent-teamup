package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

const conversationReceiptLifetime = 10 * time.Minute
const conversationNotRunning = "This agent isn't running. Start it to send it a message."

type conversationInput struct {
	ctx   context.Context
	read  teamup.ConversationRead
	reply chan *conversationReceipt
}

type conversationReceipt struct {
	digest   [sha256.Size]byte
	done     chan struct{}
	finished time.Time
	answer   teamup.ConversationAnswer
}

func (p *conversationReceipt) finish(now time.Time, answer teamup.ConversationAnswer) {
	p.finished, p.answer = now, answer
	close(p.done)
}

func (h *Host) ConversationInput(ctx context.Context, read teamup.ConversationRead) teamup.ConversationAnswer {
	h.registryMu.RLock()
	a := h.actors[read.MemberID]
	h.registryMu.RUnlock()
	if a == nil {
		return conversationRefused("This machine has no record of this worker.")
	}
	return a.conversationInput(ctx, read)
}

func (a *Actor) conversationInput(ctx context.Context, read teamup.ConversationRead) teamup.ConversationAnswer {
	input := &conversationInput{ctx: ctx, read: read, reply: make(chan *conversationReceipt, 1)}
	a.inboxMu.Lock()
	a.inbox = append(a.inbox, actorInput{conversation: input})
	a.inboxMu.Unlock()
	a.signalInput()
	var p *conversationReceipt
	select {
	case <-ctx.Done():
		return teamup.ConversationAnswer{}
	case <-a.done:
		return conversationRefused(conversationNotRunning)
	case p = <-input.reply:
	}
	select {
	case <-ctx.Done():
		return teamup.ConversationAnswer{}
	case <-p.done:
		return p.answer
	}
}

func (a *Actor) handleConversation(actorCtx context.Context, input *conversationInput) {
	ctx, read := input.ctx, input.read
	if ctx.Err() != nil {
		return
	}
	p := &conversationReceipt{done: make(chan struct{})}
	if read.Op == "commands" {
		if a.worker.State != "running" {
			p.finish(a.options.Now(), conversationRefused(conversationNotRunning))
			input.reply <- p
			return
		}
		commands, err := a.app.Commands(ctx, a.subject())
		answer := teamup.ConversationAnswer{}
		if err != nil {
			answer = conversationAdapterError(err)
		} else {
			commands = adapter.BoundAppCommands(commands)
			answer.Commands = &commands
		}
		p.finish(a.options.Now(), answer)
		input.reply <- p
		return
	}
	now := a.options.Now()
	for key, receipt := range a.conversationSends {
		select {
		case <-receipt.done:
			if !now.Before(receipt.finished.Add(conversationReceiptLifetime)) {
				delete(a.conversationSends, key)
			}
		default:
		}
	}
	p.digest = sha256.Sum256([]byte(read.Text))
	if earlier := a.conversationSends[read.SendKey]; earlier != nil {
		if earlier.digest != p.digest {
			p.finish(now, conversationRefused("Idempotency key conflicts with an earlier request."))
			input.reply <- p
		} else {
			input.reply <- earlier
		}
		return
	}
	if a.conversationSends == nil {
		a.conversationSends = make(map[string]*conversationReceipt)
	}
	a.conversationSends[read.SendKey] = p
	if a.worker.State != "running" {
		p.finish(now, conversationRefused(conversationNotRunning))
		input.reply <- p
		return
	}
	var result adapter.SendResult
	var wait adapter.ConversationWait
	var err error
	if app, asynchronous := a.app.(adapter.ConversationSender); asynchronous {
		result, wait, err = app.BeginSend(ctx, a.subject(), read.Text)
	} else {
		result, err = a.app.Send(ctx, a.subject(), read.Text)
	}
	if wait != nil && err == nil {
		go func() {
			result, err := wait(actorCtx)
			p.finish(a.options.Now(), conversationSendAnswer(result, err))
		}()
	} else {
		p.finish(a.options.Now(), conversationSendAnswer(result, err))
	}
	input.reply <- p
}

func conversationSendAnswer(result adapter.SendResult, err error) teamup.ConversationAnswer {
	if err != nil {
		return conversationAdapterError(err)
	}
	return teamup.ConversationAnswer{Sent: &result}
}

func conversationAdapterError(err error) teamup.ConversationAnswer {
	var refusal *adapter.UserActionError
	if errors.As(err, &refusal) {
		return conversationRefused(refusal.Text)
	}
	return conversationRefused("The app couldn't handle the conversation request.")
}

func conversationRefused(text string) teamup.ConversationAnswer {
	if text == "" {
		text = "The app refused the conversation request."
	}
	return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "worker_refused", Text: adapter.CutReply(text)}}
}
