package hostservice

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/worker"
)

type conversationClient interface {
	ConversationReads(context.Context) ([]teamup.ConversationRead, error)
	AnswerConversation(context.Context, string, teamup.ConversationAnswer) error
}

// conversationLoop owns one outstanding poll. History uses a database snapshot
// and a short-lived adapter, while input uses the running worker's actor.
func conversationLoop(ctx context.Context, room conversationClient, store *worker.HostStore, factories map[string]Factory, host *worker.Host) {
	serveConversationReads(ctx, room, func(ctx context.Context, read teamup.ConversationRead) teamup.ConversationAnswer {
		switch read.Op {
		case "commands", "send":
			return host.ConversationInput(ctx, read)
		case "read":
			return readConversation(ctx, store, factories, read)
		default:
			return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "input_invalid", Text: "Unknown conversation operation."}}
		}
	}, 8*time.Second)
}

func serveConversationReads(ctx context.Context, room conversationClient, readOne func(context.Context, teamup.ConversationRead) teamup.ConversationAnswer, bound time.Duration) {
	slots := make(chan struct{}, 4)
	var readers sync.WaitGroup
	defer readers.Wait()
	for ctx.Err() == nil {
		reads, err := room.ConversationReads(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("Conversation reads: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		received := time.Now()
		for _, read := range reads {
			readers.Add(1)
			go func() {
				defer readers.Done()
				deadline := received.Add(bound)
				bounded, cancel := context.WithDeadline(ctx, deadline)
				defer cancel()
				answer := teamup.ConversationAnswer{}
				select {
				case slots <- struct{}{}:
					if bounded.Err() == nil && time.Now().Before(deadline) {
						answer = readOne(bounded, read)
					}
					<-slots
				case <-bounded.Done():
				}
				if bounded.Err() != nil || !time.Now().Before(deadline) {
					switch read.Op {
					case "send":
						// A send might have taken effect. Let the room report
						// an unconfirmed send so Retry uses the original key.
						return
					case "commands":
						answer = teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "worker_refused", Text: "Reading the app's commands took too long. Try again."}}
					default:
						answer = teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "conversation_unreadable", Text: "Reading the conversation took too long. Try again."}}
					}
				}
				cancel()
				if ctx.Err() != nil {
					return
				}
				reply, cancelReply := context.WithTimeout(ctx, time.Second)
				defer cancelReply()
				if err := room.AnswerConversation(reply, read.ReadID, answer); err != nil {
					var refusal *teamup.ResponseError
					if !errors.As(err, &refusal) || refusal.Status != 404 {
						log.Printf("Conversation answer %s: %v", read.ReadID, err)
					}
				}
			}()
		}
	}
}

func readConversation(ctx context.Context, store *worker.HostStore, factories map[string]Factory, read teamup.ConversationRead) teamup.ConversationAnswer {
	w, err := store.HistoryWorker(ctx, read.MemberID)
	if err != nil {
		text := "This machine has no record of this worker."
		if !errors.Is(err, sql.ErrNoRows) {
			text = "The worker's history couldn't be read."
			log.Printf("Conversation store %s: %v", read.MemberID, err)
		}
		return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "conversation_unreadable", Text: text}}
	}
	if w.SubjectValue == nil || w.SubjectNamespace == nil {
		return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "conversation_unreadable", Text: appName(w.Adapter) + " has no saved history for this conversation."}}
	}
	factory, ok := factories[w.Adapter]
	if !ok {
		log.Printf("Conversation %s: no factory for %s", read.MemberID, w.Adapter)
		return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "conversation_unreadable", Text: appName(w.Adapter) + "'s history couldn't be read."}}
	}
	page, err := factory().History(ctx, adapter.Subject{Namespace: *w.SubjectNamespace, Value: *w.SubjectValue}, w.Folder, adapter.HistoryQuery{Before: read.Before, After: read.After})
	if err != nil {
		log.Printf("Conversation %s: %v", read.MemberID, err)
		if errors.Is(err, conversation.ErrCursor) {
			return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "input_invalid", Text: "cursor is invalid"}}
		}
		text := appName(w.Adapter) + "'s history couldn't be read."
		var action *adapter.UserActionError
		if errors.As(err, &action) {
			text = action.Text
		}
		return teamup.ConversationAnswer{Error: &teamup.ConversationError{Code: "conversation_unreadable", Text: text}}
	}
	return teamup.ConversationAnswer{Page: &page}
}

func (c *candidateReportClient) PutWorkerActivity(ctx context.Context, member string, text *string) error {
	if target, ok := c.Client.(interface {
		PutWorkerActivity(context.Context, string, *string) error
	}); ok {
		return target.PutWorkerActivity(ctx, member, text)
	}
	return errors.New("host client cannot report activity")
}
