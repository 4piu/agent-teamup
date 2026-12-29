package acp

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestConversationCaptureACPCatalogAndOnlyThisPrompt(t *testing.T) {
	c, frames := newTaskTestController(t)
	const other = "ff3a8cbc-b91f-4872-a835-672a6dc8f345"
	update := func(session string, data map[string]any) {
		c.recordUpdate(mustJSON(map[string]any{"sessionId": session, "update": data}))
	}
	chunk := func(session, text string) {
		update(session, map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
	}
	update(fixtureSessionID, map[string]any{
		"sessionUpdate":     "available_commands_update",
		"availableCommands": []any{map[string]any{"name": "session", "description": "Session info", "input": map[string]string{"hint": "action"}}},
	})
	catalog := c.Commands(fixtureSessionID)
	if len(catalog) != 1 || catalog[0].Name != "session" || catalog[0].Hint != "action" || catalog[0].Description != "Session info" ||
		catalog[0].Turn != nil || len(c.Commands(other)) != 0 {
		t.Fatalf("catalog = %+v", catalog)
	}
	chunk(fixtureSessionID, "before-prompt")
	task, err := c.StartPrompt(testContext(t), fixtureSessionID, "/session", PromptOptions{CaptureReply: true})
	if err != nil {
		t.Fatal(err)
	}
	wait := task.LocalReply(task.Retired())
	receiveTaskFrame(t, frames, "session/prompt")
	chunk(other, "other session")
	chunk(fixtureSessionID, "line one\n")
	chunk(fixtureSessionID, strings.Repeat("界", 30000))
	chunk(fixtureSessionID, "after truncation")
	completeTestTask(task, "end_turn")
	result, err := wait(testContext(t))
	if err != nil || result.Outcome != "done" || result.Reply == nil ||
		!strings.HasPrefix(*result.Reply, "line one\n界") || !strings.HasSuffix(*result.Reply, "…") ||
		!utf8.ValidString(*result.Reply) || len(*result.Reply) > 65536 {
		t.Fatalf("unexpected direct reply outcome %q: %v", result.Outcome, err)
	}
	waitTaskRetired(t, task)

	task, err = c.StartPrompt(testContext(t), fixtureSessionID, "/slow", PromptOptions{CaptureReply: true})
	if err != nil {
		t.Fatal(err)
	}
	wait = task.LocalReply(task.Retired())
	receiveTaskFrame(t, frames, "session/prompt")
	departed, cancel := context.WithCancel(context.Background())
	cancel()
	result, err = wait(departed)
	if err != nil || result.Outcome != "sent" || result.Reply != nil {
		t.Fatalf("departed result = %+v, %v", result, err)
	}
	completeTestTask(task, "end_turn")
	if end, err := task.Wait(testContext(t)); err != nil || end.StopReason != "end_turn" || end.CancelRequested != "" {
		t.Fatalf("departed waiter changed prompt: %+v, %v", end, err)
	}
}

func TestConversationACPReplyWaitEndsAfterFiveSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := &PromptTask{controller: &Controller{}, done: make(chan struct{})}
		started := time.Now()
		result, err := task.LocalReply(task.Retired())(t.Context())
		if err != nil || result.Outcome != "sent" || result.Reply != nil {
			t.Fatalf("long prompt = %+v, %v", result, err)
		}
		if elapsed := time.Since(started); elapsed != 5*time.Second {
			t.Fatalf("waited %v; want five seconds", elapsed)
		}
		if task.finished || task.cancellationReason != "" {
			t.Fatal("the reply wait changed the ongoing prompt")
		}
	})
}

func TestConversationACPTimelyReplyWaitsForAdapterReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		task := &PromptTask{
			controller: &Controller{},
			done:       make(chan struct{}),
			finishedAt: time.Now(),
			result:     PromptResult{StopReason: "end_turn"},
			reply:      "Local reply.",
		}
		close(task.done)
		ready := make(chan struct{})
		replied := make(chan struct{})
		go func() {
			defer close(replied)
			result, err := task.LocalReply(ready)(t.Context())
			if err != nil || result.Outcome != "done" || result.Reply == nil || *result.Reply != task.reply {
				t.Errorf("local reply = %+v, %v", result, err)
			}
		}()
		synctest.Wait()
		select {
		case <-replied:
			t.Fatal("reply visible before the adapter reopened admission")
		default:
		}
		close(ready)
		<-replied
	})
}
