package acp

import "testing"

func TestFirstUpdateAfterSubmissionClosesStartedOnce(t *testing.T) {
	const other = "22222222-2222-4222-8222-222222222222"
	task := &PromptTask{sessionID: fixtureSessionID, started: make(chan struct{})}
	controller := &Controller{tasks: map[string]*PromptTask{fixtureSessionID: task}}
	update := func(session string) {
		controller.recordUpdate([]byte(`{"sessionId":"` + session + `","update":{"sessionUpdate":"usage_update"}}`))
	}
	closed := func() bool {
		select {
		case <-task.Started():
			return true
		default:
			return false
		}
	}
	update(fixtureSessionID) // before the prompt was submitted: an earlier turn's
	if closed() {
		t.Fatal("an update before submission started the task")
	}
	task.submitted = true
	update(other) // another session
	if closed() {
		t.Fatal("another session's update started the task")
	}
	update(fixtureSessionID)
	if !closed() {
		t.Fatal("the first update after submission did not start the task")
	}
	update(fixtureSessionID) // must not close twice
}
