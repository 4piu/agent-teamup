package claude

import (
	"context"
	"testing"
)

// The hook only records native activity and receipt correlation; its result
// never injects the superseded mailbox summary into the conversation.
func TestPromptHookRequiresPromptAndAddsNoContext(t *testing.T) {
	room := byocRoom()
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connector.Close(context.Background()) })
	if _, _, err := connector.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit"}); err == nil {
		t.Fatal("missing prompt accepted")
	}
	result, output, err := connector.sessionEvent(context.Background(), nil, sessionEventInput{NativeSubject: testSessionID, Event: "user_prompt_submit", Prompt: ptr("")})
	if err != nil || !output.Observed || result != nil {
		t.Fatalf("hook=%+v %+v %v", result, output, err)
	}
}
