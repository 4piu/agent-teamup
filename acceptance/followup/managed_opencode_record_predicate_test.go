//go:build acceptance && managedagents

package followup

import "testing"

// The native-record predicate (no model, no room) checks that it
// accepts only a completed call of Teamup's send tool inside the turn that
// Answers the marked user message.
func TestManagedOpenCodeSendRecordPredicate(t *testing.T) {
	tool := func(name string, calls ...map[string]any) map[string]any {
		list := make([]any, 0, len(calls))
		for _, c := range calls {
			list = append(list, c)
		}
		return map[string]any{"type": "assistant", "content": []any{map[string]any{
			"type": "tool", "name": "execute",
			"state": map[string]any{"status": "completed", "metadata": map[string]any{"toolCalls": list}},
		}}}
	}
	send := func(status string) map[string]any { return map[string]any{"tool": "teamup.send", "status": status} }
	user := func(text string) map[string]any { return map[string]any{"type": "user", "text": text} }
	// Newest first, as the session lists them.
	cases := []struct {
		name string
		msgs []map[string]any
		want bool
	}{
		{"completed send in this turn", []map[string]any{tool("execute", send("completed")), user("(T-NOW) go")}, true},
		{"errored send only", []map[string]any{tool("execute", send("error")), user("(T-NOW) go")}, false},
		{"completed unrelated tool and teamup text", []map[string]any{
			{"type": "assistant", "content": []any{
				map[string]any{"type": "text", "text": "teamup send done"},
				map[string]any{"type": "tool", "name": "shell", "state": map[string]any{"status": "completed", "metadata": map[string]any{"toolCalls": []any{map[string]any{"tool": "bash", "status": "completed"}}}}},
			}}, user("(T-NOW) go")}, false},
		{"completed send belongs to an earlier turn", []map[string]any{tool("execute"), user("(T-NOW) go"), tool("execute", send("completed")), user("(T-OLD) before")}, false},
		{"errors then a completed send", []map[string]any{tool("execute", send("completed")), tool("execute", send("error")), user("(T-NOW) go")}, true},
	}
	for _, c := range cases {
		if got := ocSendCompleted(ocTurnAssistant(c.msgs, "T-NOW")); got != c.want {
			t.Errorf("%s: ocSendCompleted = %v, want %v", c.name, got, c.want)
		}
	}
}
