package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

func hookFixtureCWD() string {
	if runtime.GOOS == "windows" {
		return `C:\work\space`
	}
	return "/work/space"
}
func hookFixtureCWDJSON() string {
	data, _ := json.Marshal(hookFixtureCWD())
	return string(data)
}
func hookInput(event, extra string) string {
	return `{"artifactDirectoryPath":"/x/brain/` + convoID + `","conversationId":"` + convoID + `","cwd":` + hookFixtureCWDJSON() + `,"hookEventName":"` + event + `"` + extra + `}`
}

func TestBuildHookRequestFromRecordedInputs(t *testing.T) {
	observed := time.Date(2026, 11, 30, 10, 0, 0, 123456789, time.UTC)
	header := "Teamup mail: 2 messages · batch " + batchA
	cases := []struct {
		name, input string
		check       func(HookRequest) bool
	}{
		{"SessionStart plan mode", hookInput("SessionStart", `,"lastUserInput":"/plan `+header+`\nbody"`),
			func(r HookRequest) bool {
				return len(r.BatchIDs) == 1 && r.BatchIDs[0] == batchA && r.InvocationNum == nil && r.FullyIdle == nil
			}},
		{"PreInvocation", hookInput("PreInvocation", `,"initialNumSteps":4,"invocationNum":1,"lastUserInput":"x"`),
			func(r HookRequest) bool {
				return r.InvocationNum != nil && *r.InvocationNum == 1 && len(r.BatchIDs) == 0
			}},
		{"PostInvocation", hookInput("PostInvocation", `,"invocationNum":0`),
			func(r HookRequest) bool { return r.InvocationNum != nil && *r.InvocationNum == 0 }},
		{"PostToolUse", hookInput("PostToolUse", `,"error":"","lastUserInput":"p"`),
			func(r HookRequest) bool {
				return r.Event == "PostToolUse" && r.InvocationNum == nil && r.ExecutionNum == nil
			}},
		{"Stop idle", hookInput("Stop", `,"continuationActive":false,"error":"","executionNum":1,"fullyIdle":true,"terminationReason":"NO_TOOL_CALL"`),
			func(r HookRequest) bool {
				return r.FullyIdle != nil && *r.FullyIdle && r.ExecutionNum != nil && *r.ExecutionNum == 1
			}},
		{"Stop not idle", hookInput("Stop", `,"executionNum":0,"fullyIdle":false`),
			func(r HookRequest) bool { return r.FullyIdle != nil && !*r.FullyIdle }},
		{"two batches and a duplicate", hookInput("PreInvocation", `,"lastUserInput":"`+header+` `+header+` Teamup mail · batch `+batchB+`"`),
			func(r HookRequest) bool {
				return len(r.BatchIDs) == 2 && r.BatchIDs[0] == batchA && r.BatchIDs[1] == batchB
			}},
	}
	for _, c := range cases {
		request, cwd, ok := buildHookRequest([]byte(c.input), observed)
		if !ok || cwd != hookFixtureCWD() || request.V != 1 || request.ConversationID != convoID ||
			request.ObservedAt != "2026-11-30T10:00:00.123Z" || !c.check(request) {
			t.Fatalf("%s: %+v ok=%v", c.name, request, ok)
		}
		wire, _ := json.Marshal(request)
		if strings.Contains(string(wire), "lastUserInput") || strings.Contains(string(wire), "body") {
			t.Fatalf("%s sends prompt text: %s", c.name, wire)
		}
	}
}

func TestBuildHookRequestLooksOnlyInTheFirst64KiBAndTakesAtMostEightIDs(t *testing.T) {
	pad := strings.Repeat("x", 64<<10)
	_, _, _ = buildHookRequest(nil, time.Now())
	request, _, ok := buildHookRequest([]byte(hookInput("PreInvocation", `,"lastUserInput":"`+pad+`Teamup mail · batch `+batchA+`"`)), time.Now())
	if !ok || len(request.BatchIDs) != 0 {
		t.Fatalf("beyond the window: %+v", request)
	}
	var many strings.Builder
	for i := 0; i < 10; i++ {
		many.WriteString("Teamup mail · batch bat_" + strings.Repeat(string(rune('a'+i)), 26) + " ")
	}
	request, _, _ = buildHookRequest([]byte(hookInput("PreInvocation", `,"lastUserInput":"`+many.String()+`"`)), time.Now())
	if len(request.BatchIDs) != 8 {
		t.Fatalf("ids = %d", len(request.BatchIDs))
	}
}

func TestBuildHookRequestRefusesOtherInput(t *testing.T) {
	for name, input := range map[string]string{
		"empty": "", "not json": "x", "array": "[]", "PreToolUse": hookInput("PreToolUse", ``),
		"unknown event":    hookInput("Notification", ``),
		"bad conversation": strings.Replace(hookInput("Stop", ``), convoID, "nope", 2),
		"relative cwd":     strings.Replace(hookInput("Stop", ``), hookFixtureCWDJSON(), `"work"`, 1),
		"upper case id":    strings.Replace(hookInput("Stop", ``), convoID, strings.ToUpper(convA), 2),
	} {
		if _, _, ok := buildHookRequest([]byte(input), time.Now()); ok {
			t.Fatalf("%s accepted", name)
		}
	}
}

// answerServer answers one request line with reply after delay.
func answerServer(t *testing.T, reply string, delay time.Duration, got chan<- string) func(ctx context.Context, address string) (net.Conn, error) {
	return func(ctx context.Context, address string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			buf := make([]byte, 8192)
			n, _ := server.Read(buf)
			if got != nil {
				got <- string(buf[:n])
			}
			time.Sleep(delay)
			_, _ = server.Write([]byte(reply))
		}()
		return client, nil
	}
}

func runHookWith(t *testing.T, input string, dial func(context.Context, string) (net.Conn, error)) (string, time.Duration) {
	t.Helper()
	var out bytes.Buffer
	start := time.Now()
	RunHook(strings.NewReader(input), &out, HookDeps{Euid: 1000, RoomID: func(string) (string, error) { return "prj_00000000000000000000000000", nil }, Dial: dial})
	return strings.TrimSpace(out.String()), time.Since(start)
}

func TestRunHookPrintsTheAnswersPrintAndNothingElse(t *testing.T) {
	got := make(chan string, 1)
	for _, c := range []struct{ reply, want string }{
		{`{"print":{}}` + "\n", `{}`},
		{`{"print":{"injectSteps":[{"userMessage":"a <b> & c"}]}}` + "\n", `{"injectSteps":[{"userMessage":"a <b> & c"}]}`},
		{`{"print":{"decision":"continue","reason":"r"}}` + "\n", `{"decision":"continue","reason":"r"}`},
	} {
		out, _ := runHookWith(t, hookInput("Stop", `,"executionNum":0,"fullyIdle":true`), answerServer(t, c.reply, 0, got))
		if out != c.want {
			t.Fatalf("out = %s, want %s", out, c.want)
		}
		sent := <-got
		var request HookRequest
		if err := json.Unmarshal([]byte(sent), &request); err != nil || request.Event != "Stop" || request.FullyIdle == nil || !*request.FullyIdle || !strings.HasSuffix(sent, "\n") {
			t.Fatalf("sent %q", sent)
		}
	}
}

func TestRunHookPrintsEmptyObjectInEveryFailureArm(t *testing.T) {
	stop := hookInput("Stop", `,"executionNum":0,"fullyIdle":true`)
	refuse := func(context.Context, string) (net.Conn, error) { return nil, io.ErrClosedPipe }
	for name, c := range map[string]struct {
		input string
		dial  func(context.Context, string) (net.Conn, error)
		limit time.Duration
	}{
		"malformed input": {"garbage", answerServer(t, `{"print":{}}`+"\n", 0, nil), 100 * time.Millisecond},
		"no listener":     {stop, refuse, 100 * time.Millisecond},
		"no answer":       {stop, answerServer(t, "", 0, nil), 100 * time.Millisecond},
		"undecodable":     {stop, answerServer(t, "not json\n", 0, nil), 100 * time.Millisecond},
		"unknown shape":   {stop, answerServer(t, `{"print":{"decision":"stop","reason":"x"}}`+"\n", 0, nil), 100 * time.Millisecond},
		"extra field":     {stop, answerServer(t, `{"print":{},"x":1}`+"\n", 0, nil), 100 * time.Millisecond},
		"slow listener":   {stop, answerServer(t, `{"print":{"decision":"continue","reason":"late"}}`+"\n", 6*time.Second, nil), 5 * time.Second},
	} {
		out, took := runHookWith(t, c.input, c.dial)
		if out != "{}" || took > c.limit+1500*time.Millisecond {
			t.Fatalf("%s: out=%q took=%v", name, out, took)
		}
	}
}
