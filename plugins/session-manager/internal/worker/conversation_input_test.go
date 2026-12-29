package worker

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type conversationInputApp struct {
	adapter.Adapter
}

func (conversationInputApp) Commands(context.Context, adapter.Subject) ([]adapter.AppCommand, error) {
	return []adapter.AppCommand{}, nil
}

func (conversationInputApp) Send(context.Context, adapter.Subject, string) (adapter.SendResult, error) {
	return adapter.Done("app answered"), nil
}

func TestConversationInputRefusesStoppedWorker(t *testing.T) {
	actor := &Actor{worker: sampleWorker(), options: ActorOptions{Now: time.Now}, app: conversationInputApp{}}
	want := teamup.ConversationError{Code: "worker_refused", Text: "This agent isn't running. Start it to send it a message."}
	for _, op := range []string{"commands", "send"} {
		t.Run(op, func(t *testing.T) {
			input := &conversationInput{
				ctx:   t.Context(),
				read:  teamup.ConversationRead{Op: op, Text: "/status", SendKey: "key"},
				reply: make(chan *conversationReceipt, 1),
			}
			actor.handleConversation(t.Context(), input)
			answer := (<-input.reply).answer
			if answer.Error == nil || *answer.Error != want || answer.Commands != nil || answer.Sent != nil {
				t.Fatalf("answer = %+v, refusal = %v, want %+v", answer, answer.Error, want)
			}
		})
	}
}

type waitingConversationApp struct {
	*landApp
	sends  chan string
	finish chan struct{}
}

func (a *waitingConversationApp) BeginSend(_ context.Context, _ adapter.Subject, text string) (adapter.SendResult, adapter.ConversationWait, error) {
	a.sends <- text
	return adapter.SendResult{}, func(ctx context.Context) (adapter.SendResult, error) {
		select {
		case <-ctx.Done():
			return adapter.SendResult{}, ctx.Err()
		case <-a.finish:
			return adapter.Done("local answer"), nil
		}
	}, nil
}

func TestConversationWaitLeavesActorAvailableAndRetriesJoin(t *testing.T) {
	app := &waitingConversationApp{
		landApp: &landApp{actorApp: &actorApp{}},
		sends:   make(chan string, 2),
		finish:  make(chan struct{}),
	}
	w := sampleWorker()
	idle, nonce := "idle", "nonce"
	w.RunSwitch, w.State, w.SubState, w.LaunchNonce = "run", "running", &idle, &nonce
	store, _ := openActorStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	landed := &landLog{}
	actor, err := NewActor(ctx, store, w.MemberID, app, &actorRoom{}, ActorOptions{
		AppName:  "Claude Code",
		Landed:   landed.add,
		StartApp: func(context.Context, WorkerRecord) (string, error) { return nonce, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	read := teamup.ConversationRead{Op: "send", Text: "/context", SendKey: "stable-key"}
	first := make(chan teamup.ConversationAnswer, 1)
	go func() { first <- actor.conversationInput(ctx, read) }()
	select {
	case text := <-app.sends:
		if text != read.Text {
			t.Fatalf("typed %q, want %q", text, read.Text)
		}
	case <-ctx.Done():
		t.Fatal("actor never admitted the send")
	}
	if _, err := actor.Handle(ctx, landing("mail")); err != nil {
		t.Fatalf("ordinary landing while waiting: %v", err)
	}
	if _, err := actor.Handle(ctx, appEvent(adapter.Event{Kind: adapter.Taken, RequestID: "mail"})); err != nil {
		t.Fatal(err)
	}
	if got := landed.all(); len(got) != 1 || got[0].id != "mail" || !got[0].started {
		t.Fatalf("landing reports: %+v", got)
	}
	retry := make(chan teamup.ConversationAnswer, 1)
	go func() { retry <- actor.conversationInput(ctx, read) }()
	close(app.finish)
	for _, answers := range []chan teamup.ConversationAnswer{first, retry} {
		select {
		case answered := <-answers:
			if answered.Error != nil || answered.Sent == nil || answered.Sent.Outcome != "done" ||
				answered.Sent.Reply == nil || *answered.Sent.Reply != "local answer" {
				t.Fatalf("answer = %+v", answered)
			}
		case <-ctx.Done():
			t.Fatal("no answer to send")
		}
	}
	select {
	case duplicate := <-app.sends:
		t.Fatalf("retry typed %q again", duplicate)
	default:
	}
}
