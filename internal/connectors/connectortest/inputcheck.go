package connectortest

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The matrix of tool inputs every route is run
// through. A route's test supplies a harness that calls one tool and reports the
// refusal text and how many times the route took a room.

const (
	// MessageID and MemberID are well-formed full IDs (canonical zero IDs) that exist nowhere.
	MessageID = "msg_00000000000000000000000000"
	MemberID  = "mem_00000000000000000000000000"
	ChannelID = "chn_00000000000000000000000000"
)

// ErrRoomTaken is what a counting room factory returns after it counts, so a
// call that is accepted ends there.
var ErrRoomTaken = errors.New("inputcheck: the test room was taken")

// Cell is one tool call.
type Cell struct {
	Name string
	Tool string
	Args string
	// Field is the text a refusal must contain: the name of the field.
	Field string
}

func send(extra string) string {
	return `{"idempotency_key":"inputcheck-1","channel_id":"` + ChannelID + `","recipient_member_ids":["` + MemberID + `"],"text":"hello"` + extra + `}`
}

// Refused cells: each is refused by the tool's own check, before any room is
// taken, with a message naming the field.
var Refused = []Cell{
	{"send bad idempotency key", "send", strings.Replace(send(""), "inputcheck-1", "bad key!", 1), "idempotency_key"},
	{"send bad format", "send", send(`,"format":"text/html"`), "format"},
	{"send relative attachment", "send", send(`,"attachment_paths":["relative/file.txt"]`), "attachment"},
	{"send missing attachment", "send", send(`,"attachment_paths":["/nonexistent-teamup-inputcheck/missing.txt"]`), "attachment"},
	{"history limit 0", "history", `{"limit":0}`, "limit"},
	{"history limit 101", "history", `{"limit":101}`, "limit"},
	{"history limit -1", "history", `{"limit":-1}`, "limit"},
	{"inbox limit 0", "inbox", `{"limit":0}`, "limit"},
	{"question_batches limit 0", "question_batches", `{"limit":0}`, "limit"},
	{"worker_history limit 0", "worker_history", `{"member_id":"` + MemberID + `","limit":0}`, "limit"},
	{"question_batch_submit no answers", "question_batch_submit", `{"message_id":"` + MessageID + `","answers":[],"idempotency_key":"inputcheck-2"}`, "answers"},
	{"message bad id", "message", `{"id":"abc"}`, "id"},
	{"history unknown field", "history", `{"limit":5,"bogus":1}`, "bogus"},
}

// Accepted cells: valid inputs and an omitted limit reach the room once.
var Accepted = []Cell{
	{Name: "send", Tool: "send", Args: send("")},
	{Name: "history omitted limit", Tool: "history", Args: `{}`},
	{Name: "history limit 5", Tool: "history", Args: `{"limit":5}`},
	{Name: "inbox omitted limit", Tool: "inbox", Args: `{}`},
	{Name: "question_batches omitted limit", Tool: "question_batches", Args: `{}`},
	{Name: "worker_history omitted limit", Tool: "worker_history", Args: `{"member_id":"` + MemberID + `"}`},
	{Name: "message", Tool: "message", Args: `{"id":"` + MessageID + `"}`},
}

// Call runs one cell on a route: the refusal text ("" when the call was not
// refused by a check) and the number of times the route took a room.
type Call func(t *testing.T, cell Cell) (refusal string, acquisitions int)

// RunMatrix runs both matrices on one route. Cells a route does not carry are
// skipped by the caller returning acquisitions = -1.
func RunMatrix(t *testing.T, call Call) {
	t.Helper()
	t.Run("refused before the room", func(t *testing.T) {
		for _, cell := range Refused {
			cell := cell
			t.Run(cell.Name, func(t *testing.T) {
				refusal, taken := call(t, cell)
				if taken < 0 {
					t.Skip("the route does not carry this tool")
				}
				if taken != 0 {
					t.Errorf("a room was taken %d time(s) before the input was refused; refusal=%q", taken, refusal)
				}
				if !strings.Contains(refusal, cell.Field) {
					t.Errorf("want a refusal naming %q, got %q", cell.Field, refusal)
				}
			})
		}
	})
	t.Run("accepted reaches the room once", func(t *testing.T) {
		for _, cell := range Accepted {
			cell := cell
			t.Run(cell.Name, func(t *testing.T) {
				refusal, taken := call(t, cell)
				if taken < 0 {
					t.Skip("the route does not carry this tool")
				}
				if taken != 1 {
					t.Errorf("want the room taken once, got %d; refusal=%q", taken, refusal)
				}
			})
		}
	})
}

// CallMCP connects an in-memory client to server, calls one tool with the raw
// JSON arguments (with meta on the call, when not nil) and returns the refusal
// text: the call's error, or the text of an error result; "" for any other
// outcome.
func CallMCP(t *testing.T, server *mcp.Server, meta mcp.Meta, tool, args string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "inputcheck", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	params := &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)}
	if meta != nil {
		params.Meta = meta
	}
	result, err := cs.CallTool(ctx, params)
	if err != nil {
		return err.Error()
	}
	if result.IsError {
		var text []string
		for _, content := range result.Content {
			if c, ok := content.(*mcp.TextContent); ok {
				text = append(text, c.Text)
			}
		}
		return strings.Join(text, "\n")
	}
	return ""
}

// ListTools returns the tools an in-memory client lists from server.
func ListTools(t *testing.T, server *mcp.Server, meta mcp.Meta) []*mcp.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "inputcheck", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	listed, err := cs.ListTools(ctx, &mcp.ListToolsParams{Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	return listed.Tools
}

// AssertInputSchemas checks that a route's published input schemas state
// the local bounds of the Interfaces table: `limit` 1 to 100 on history, inbox,
// question_batches and worker_history; the `format` enum of send; `answers` with
// at least one item on question_batch_submit; and an idempotency_key pattern that
// accepts a valid key and refuses a bad one on send and question_batch_submit.
func AssertInputSchemas(t *testing.T, tools []*mcp.Tool) {
	t.Helper()
	schemas := map[string]map[string]any{}
	for _, tool := range tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: input schema is not an object: %v", tool.Name, err)
		}
		schemas[tool.Name] = schema
	}
	AssertSchemaMap(t, schemas)
}

// AssertSchemaMap is AssertInputSchemas for schemas already read as JSON
// objects, keyed by the tool's bare name (history, send, ...); the bridges'
// generated JavaScript publishes its schemas this way.
func AssertSchemaMap(t *testing.T, schemas map[string]map[string]any) {
	t.Helper()
	property := func(tool, name string) map[string]any {
		t.Helper()
		schema, ok := schemas[tool]
		if !ok {
			t.Errorf("%s: the route publishes no such tool", tool)
			return nil
		}
		props, _ := schema["properties"].(map[string]any)
		p, _ := props[name].(map[string]any)
		if p == nil {
			t.Errorf("%s: the input schema has no %q property", tool, name)
		}
		return p
	}
	for _, tool := range []string{"history", "inbox", "question_batches", "worker_history"} {
		if p := property(tool, "limit"); p != nil {
			if min, _ := p["minimum"].(float64); min != 1 {
				t.Errorf("%s: limit minimum = %v, want 1", tool, p["minimum"])
			}
			if max, _ := p["maximum"].(float64); max != 100 {
				t.Errorf("%s: limit maximum = %v, want 100", tool, p["maximum"])
			}
		}
	}
	if p := property("send", "format"); p != nil {
		enum, _ := p["enum"].([]any)
		if len(enum) != 2 || !((enum[0] == "text/plain" && enum[1] == "text/markdown") || (enum[0] == "text/markdown" && enum[1] == "text/plain")) {
			t.Errorf("send: format enum = %v, want text/plain and text/markdown", p["enum"])
		}
	}
	if p := property("question_batches", "state"); p != nil {
		enum, _ := p["enum"].([]any)
		want := []any{"open", "answered", "withdrawn", "dismissed"}
		if !slices.Equal(enum, want) {
			t.Errorf("question_batches: state enum = %v, want %v", p["enum"], want)
		}
	}
	if p := property("question_batch_submit", "answers"); p != nil {
		if min, _ := p["minItems"].(float64); min < 1 {
			t.Errorf("question_batch_submit: answers minItems = %v, want at least 1", p["minItems"])
		}
	}
	for _, tool := range []string{"send", "question_batch_submit"} {
		p := property(tool, "idempotency_key")
		if p == nil {
			continue
		}
		pattern, _ := p["pattern"].(string)
		if pattern == "" {
			t.Errorf("%s: idempotency_key has no pattern", tool)
			continue
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			t.Errorf("%s: idempotency_key pattern %q: %v", tool, pattern, err)
			continue
		}
		if !re.MatchString("Valid.key_1~x-") || re.MatchString("bad key!") || re.MatchString("") {
			t.Errorf("%s: idempotency_key pattern %q does not accept a valid key and refuse a bad one", tool, pattern)
		}
	}
}
