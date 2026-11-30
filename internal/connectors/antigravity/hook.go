package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Hook socket and hook command (spec AB-4, AB-5).
const (
	hookInputLimit      = 1 << 20
	hookHeaderWindow    = 64 << 10
	hookMaxBatchIDs     = 8
	hookConnectTimeout  = time.Second
	hookAnswerTimeout   = 3 * time.Second
	hookTotalTimeout    = 5 * time.Second
	hookServeTimeout    = time.Second
	hookRequestMaxBytes = 4096
	hookAnswerMaxBytes  = 1 << 20
)

// batchHeaderPattern finds a Teamup batch header anywhere in the prompt text
// (plan mode records the person's input with a `/plan ` prefix).
var batchHeaderPattern = regexp.MustCompile(`Teamup mail(?:: (?:1 message|[0-9]+ messages))? · batch (bat_[0-9a-z]{26})`)

var canonicalConversation = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// IsConversationID reports a canonical lower-case conversation UUID.
func IsConversationID(value string) bool {
	if !canonicalConversation.MatchString(value) {
		return false
	}
	_, err := uuid.Parse(value)
	return err == nil
}

// HookAddress is the abstract Unix socket address of a conversation's hook listener.
func HookAddress(euid int, roomID, conversationID string) string {
	return "@teamup-agy-v1-u" + strconv.Itoa(euid) + "-" + roomID + "-" + conversationID
}

// HookRequest is the one request line the hook command sends.
type HookRequest struct {
	V              int      `json:"v"`
	Event          string   `json:"event"`
	ConversationID string   `json:"conversation_id"`
	ObservedAt     string   `json:"observed_at"`
	BatchIDs       []string `json:"batch_ids"`
	InvocationNum  *int     `json:"invocation_num"`
	ExecutionNum   *int     `json:"execution_num"`
	FullyIdle      *bool    `json:"fully_idle"`
}

// Answer prints, as raw JSON of the three allowed shapes.
type hookAnswer struct {
	Print json.RawMessage `json:"print"`
}

const emptyHookAnswer = "{}"

func validHookEvent(event string) bool {
	for _, name := range hookEvents {
		if name == event {
			return true
		}
	}
	return false
}

// buildHookRequest turns a hook's stdin into the socket request; false means
// the input isn't one Teamup answers (AB-5).
func buildHookRequest(data []byte, observed time.Time) (HookRequest, string, bool) {
	var input struct {
		Event          string `json:"hookEventName"`
		ConversationID string `json:"conversationId"`
		CWD            string `json:"cwd"`
		LastUserInput  string `json:"lastUserInput"`
		InvocationNum  *int   `json:"invocationNum"`
		ExecutionNum   *int   `json:"executionNum"`
		FullyIdle      *bool  `json:"fullyIdle"`
	}
	if json.Unmarshal(data, &input) != nil || !validHookEvent(input.Event) ||
		!IsConversationID(input.ConversationID) || !filepath.IsAbs(input.CWD) {
		return HookRequest{}, "", false
	}
	request := HookRequest{
		V: 1, Event: input.Event, ConversationID: input.ConversationID,
		ObservedAt: observed.UTC().Format("2006-01-02T15:04:05.000Z"), BatchIDs: []string{},
	}
	text := input.LastUserInput
	if len(text) > hookHeaderWindow {
		text = text[:hookHeaderWindow]
	}
	seen := map[string]bool{}
	for _, match := range batchHeaderPattern.FindAllStringSubmatch(text, -1) {
		if !seen[match[1]] && len(request.BatchIDs) < hookMaxBatchIDs {
			seen[match[1]] = true
			request.BatchIDs = append(request.BatchIDs, match[1])
		}
	}
	switch input.Event {
	case "PreInvocation", "PostInvocation":
		request.InvocationNum = input.InvocationNum
	case "Stop":
		request.ExecutionNum, request.FullyIdle = input.ExecutionNum, input.FullyIdle
	}
	return request, input.CWD, true
}

// HookDeps are the hook command's seams.
type HookDeps struct {
	Now func() time.Time
	// RoomID names the room of the project that contains cwd.
	RoomID func(cwd string) (string, error)
	Euid   int
	Dial   func(ctx context.Context, address string) (net.Conn, error)
}

// RunHook is `teamup connector antigravity hook`: one hook input in, one
// answer out, always `{}` when anything fails, always exit 0.
func RunHook(stdin io.Reader, stdout io.Writer, deps HookDeps) {
	fmt.Fprintln(stdout, runHookAnswer(stdin, deps))
}

func runHookAnswer(stdin io.Reader, deps HookDeps) string {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	entry := now()
	ctx, cancel := context.WithTimeout(context.Background(), hookTotalTimeout)
	defer cancel()
	type result struct{ answer string }
	done := make(chan result, 1)
	go func() { done <- result{hookExchange(ctx, stdin, deps, entry)} }()
	select {
	case r := <-done:
		return r.answer
	case <-ctx.Done():
		return emptyHookAnswer
	}
}

func hookExchange(ctx context.Context, stdin io.Reader, deps HookDeps, entry time.Time) string {
	data, err := io.ReadAll(io.LimitReader(stdin, hookInputLimit))
	if err != nil {
		return emptyHookAnswer
	}
	request, cwd, ok := buildHookRequest(data, entry)
	if !ok || deps.RoomID == nil {
		return emptyHookAnswer
	}
	roomID, err := deps.RoomID(cwd)
	if err != nil || roomID == "" {
		return emptyHookAnswer
	}
	dial := deps.Dial
	if dial == nil {
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", address)
		}
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, hookConnectTimeout)
	defer cancelDial()
	connection, err := dial(dialCtx, HookAddress(deps.Euid, roomID, request.ConversationID))
	if err != nil {
		return emptyHookAnswer
	}
	defer connection.Close()
	deadline := entry.Add(hookAnswerTimeout)
	if deps.Now != nil { // a fake clock only stamps the request
		deadline = time.Now().Add(hookAnswerTimeout)
	}
	_ = connection.SetDeadline(deadline)
	line, err := json.Marshal(request)
	if err != nil || len(line) > hookRequestMaxBytes {
		return emptyHookAnswer
	}
	if _, err := connection.Write(append(line, '\n')); err != nil {
		return emptyHookAnswer
	}
	reply, err := bufio.NewReaderSize(io.LimitReader(connection, hookAnswerMaxBytes), 64<<10).ReadBytes('\n')
	if err != nil {
		return emptyHookAnswer
	}
	return decodeHookAnswer(reply)
}

// decodeHookAnswer accepts exactly the three shapes AB-5 lists.
func decodeHookAnswer(line []byte) string {
	var answer hookAnswer
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&answer) != nil || len(answer.Print) == 0 {
		return emptyHookAnswer
	}
	var shape struct {
		InjectSteps []struct {
			UserMessage *string `json:"userMessage"`
		} `json:"injectSteps"`
		Decision *string `json:"decision"`
		Reason   *string `json:"reason"`
	}
	strict := json.NewDecoder(bytes.NewReader(answer.Print))
	strict.DisallowUnknownFields()
	if strict.Decode(&shape) != nil {
		return emptyHookAnswer
	}
	switch {
	case string(bytes.TrimSpace(answer.Print)) == "{}":
		return emptyHookAnswer
	case len(shape.InjectSteps) == 1 && shape.InjectSteps[0].UserMessage != nil && shape.Decision == nil && shape.Reason == nil:
	case shape.InjectSteps == nil && shape.Decision != nil && *shape.Decision == "continue" && shape.Reason != nil:
	default:
		return emptyHookAnswer
	}
	var compact bytes.Buffer
	encoder := json.NewEncoder(&compact)
	encoder.SetEscapeHTML(false)
	var raw any
	if err := json.Unmarshal(answer.Print, &raw); err != nil {
		return emptyHookAnswer
	}
	if err := encoder.Encode(raw); err != nil {
		return emptyHookAnswer
	}
	return strings.TrimRight(compact.String(), "\n")
}

// DefaultHookDeps are the real command's seams; roomID discovers the project
// the launcher selected from the hook's working folder.
func DefaultHookDeps(roomID func(cwd string) (string, error)) HookDeps {
	return HookDeps{RoomID: roomID, Euid: os.Geteuid()}
}
