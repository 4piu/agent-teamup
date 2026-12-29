//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// claudeStreamRun is one Claude -p run read from --output-format stream-json:
// the native tool calls the model made, in order, and the final result.
type claudeStreamRun struct {
	Tools       []string
	JoinResults []claudeJoinResult
	Result      string
	SessionID   string
}

type claudeJoinResult struct {
	ID      string
	Outcome string
}

// parseClaudeStream reads Claude's stream-json event lines. A tool call is an
// assistant message content item of type tool_use; the run ends with a result.
func parseClaudeStream(output []byte) (claudeStreamRun, error) {
	var run claudeStreamRun
	sawResult := false
	joinByID := make(map[string]int)
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var event struct {
			Type      string `json:"type"`
			Result    string `json:"result"`
			SessionID string `json:"session_id"`
			Message   struct {
				Content []struct {
					Type      string          `json:"type"`
					Name      string          `json:"name"`
					ID        string          `json:"id"`
					ToolUseID string          `json:"tool_use_id"`
					IsError   bool            `json:"is_error"`
					Content   json.RawMessage `json:"content"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if event.SessionID != "" {
			run.SessionID = event.SessionID
		}
		switch event.Type {
		case "assistant":
			for _, item := range event.Message.Content {
				if item.Type == "tool_use" {
					run.Tools = append(run.Tools, item.Name)
					if item.Name == "mcp__teamup__join" {
						if item.ID != "" {
							joinByID[item.ID] = len(run.JoinResults)
						}
						run.JoinResults = append(run.JoinResults, claudeJoinResult{ID: item.ID, Outcome: "tool result missing"})
					}
				}
			}
		case "user":
			for _, item := range event.Message.Content {
				index, joined := joinByID[item.ToolUseID]
				if item.Type != "tool_result" || !joined {
					continue
				}
				outcome := "ok"
				if item.IsError {
					outcome = fmt.Sprintf("error: %s", item.Content)
				}
				run.JoinResults[index].Outcome = outcome
			}
		case "result":
			run.Result, sawResult = event.Result, true
		}
	}
	if err := scanner.Err(); err != nil {
		return run, err
	}
	if !sawResult {
		return run, fmt.Errorf("stream-json output has no result event")
	}
	return run, nil
}

func countTool(tools []string, name string) int {
	count := 0
	for _, tool := range tools {
		if tool == name {
			count++
		}
	}
	return count
}

// openCodeTrace is one `opencode run --format json` stream, decoded by its
// actual schema (opencode 2.0.x run command): every line is an object
// {type, timestamp, sessionID, part}, and a tool call is a "tool_use" event
// whose part has type "tool" and the tool's name in part.tool. OpenCode 2.0.22
// exposes plugin tools only through its code-mode "execute" tool: the model's
// script calls tools.teamup.join(...), and the event records each nested call
// in part.state.metadata.metadata.toolCalls.
type openCodeTrace struct {
	Sessions []string
	Tools    []string
}

// openCodeEventTypes is every event type the installed run command emits
// (its D("<type>", …) calls). Any other type means the schema changed.
var openCodeEventTypes = map[string]bool{
	"text": true, "reasoning": true, "tool_use": true, "step_start": true, "step_finish": true, "error": true,
}

// openCodeSessionsForCleanup collects top-level session IDs from every line
// that decodes, ignoring the rest. It is for cleanup ownership only and never
// evidence; parseOpenCodeTrace stays strict.
func openCodeSessionsForCleanup(output []byte) []string {
	seen := map[string]bool{}
	var ids []string
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		var event struct {
			SessionID string `json:"sessionID"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) == nil && event.SessionID != "" && !seen[event.SessionID] {
			seen[event.SessionID] = true
			ids = append(ids, event.SessionID)
		}
	}
	return ids
}

// runCleanupSteps attempts every step, even after a failure, and returns all
// errors, so one failed step never skips the others.
func runCleanupSteps(steps ...func() error) []error {
	var errs []error
	for _, step := range steps {
		if err := step(); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// parseOpenCodeTrace rejects any malformed or unrecognized line, so a
// truncated or changed stream can never serve as negative evidence.
func parseOpenCodeTrace(output []byte) (openCodeTrace, error) {
	var trace openCodeTrace
	seen := map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	lines := 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		lines++
		var event struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionID"`
			Part      *struct {
				Type  string `json:"type"`
				Tool  string `json:"tool"`
				State struct {
					Metadata struct {
						Metadata *struct {
							ToolCalls *[]struct {
								Tool string `json:"tool"`
							} `json:"toolCalls"`
							Truncated bool `json:"truncated"`
						} `json:"metadata"`
					} `json:"metadata"`
				} `json:"state"`
			} `json:"part"`
		}
		if err := json.Unmarshal(line, &event); err != nil || !openCodeEventTypes[event.Type] {
			return trace, fmt.Errorf("unrecognized OpenCode event line %d: %.200s", lines, line)
		}
		if event.SessionID != "" && !seen[event.SessionID] {
			seen[event.SessionID] = true
			trace.Sessions = append(trace.Sessions, event.SessionID)
		}
		if event.Type == "tool_use" {
			if event.Part == nil || event.Part.Type != "tool" || event.Part.Tool == "" {
				return trace, fmt.Errorf("tool_use event without a tool part on line %d", lines)
			}
			trace.Tools = append(trace.Tools, event.Part.Tool)
			if event.Part.Tool == "execute" {
				// Nested calls are the only record of plugin tool use, so a
				// missing or truncated list can never count as "no call".
				nested := event.Part.State.Metadata.Metadata
				if nested == nil || nested.ToolCalls == nil || nested.Truncated {
					return trace, fmt.Errorf("execute event without a complete nested tool-call list on line %d", lines)
				}
				for _, call := range *nested.ToolCalls {
					if call.Tool == "" {
						return trace, fmt.Errorf("execute event with an unnamed nested call on line %d", lines)
					}
					trace.Tools = append(trace.Tools, call.Tool)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return trace, err
	}
	if lines == 0 {
		return trace, fmt.Errorf("empty OpenCode event stream")
	}
	return trace, nil
}

// teamupCalls counts calls of one Teamup tool, accepting the plugin's
// namespaced spellings.
func (trace openCodeTrace) teamupCalls(tool string) int {
	return countTool(trace.Tools, "teamup_"+tool) + countTool(trace.Tools, "teamup."+tool)
}

// liveJoinedMember is an enrolled agent read directly from a disposable room.
type liveJoinedMember struct {
	MemberID string
	Subject  string
	Revision int64
	Intents  int64
}

// readJoinedMembers lists every enrolled (revision >= 1) member of a
// namespace, with its join-intent count.
func readJoinedMembers(t *testing.T, projectPath, namespace string) []liveJoinedMember {
	t.Helper()
	path := filepath.Join(projectPath, ".teamup", "data", "room.sqlite3")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		// A harness-started room creates its database lazily: nobody has
		// joined a room that does not exist yet.
		return nil
	}
	database, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := database.QueryContext(ctx, `SELECT a.member_id, a.connector_subject_value, a.byoc_enrollment_revision,
		(SELECT COUNT(*) FROM agent_join_intents i WHERE i.connector_namespace = a.connector_namespace AND i.connector_subject_value = a.connector_subject_value)
		FROM agent_members a WHERE a.connector_namespace = ? AND a.byoc_enrollment_revision >= 1 ORDER BY a.member_id`, namespace)
	if err != nil {
		t.Fatalf("read joined members: %v", err)
	}
	defer rows.Close()
	var members []liveJoinedMember
	for rows.Next() {
		var member liveJoinedMember
		if err := rows.Scan(&member.MemberID, &member.Subject, &member.Revision, &member.Intents); err != nil {
			t.Fatal(err)
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read joined members: %v", err)
	}
	return members
}

// runBounded runs one command under a hard deadline and returns its combined
// output even on failure. WaitDelay bounds the wait for inherited pipes after
// the deadline kills the process, so a hung child cannot hang the caller.
func runBounded(timeout time.Duration, directory string, environment []string, name string, arguments ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, name, arguments...)
	command.Dir = directory
	command.Env = environment
	command.WaitDelay = 5 * time.Second
	return command.CombinedOutput()
}

// ownedDeleteError reports whether an owned-resource DELETE left the resource
// in place. Already gone (404) counts as deleted; a transport failure (0) or
// any other status is an incomplete cleanup.
func ownedDeleteError(resource string, status int) error {
	if status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	return fmt.Errorf("delete %s: status %d", resource, status)
}

// retainScratchOnCleanupFailure keeps the disposable scratch area, renamed, so
// evidence (and any process that may still be using it) survives the
// harness's final RemoveAll, and fails the test.
func retainScratchOnCleanupFailure(t *testing.T, harness *runtimeHarness, format string, args ...any) {
	t.Helper()
	retained, err := retainScratch(harness.root)
	if err != nil {
		t.Errorf("could not retain scratch %s: %v", harness.root, err)
	}
	t.Errorf(format+" (scratch retained at %s)", append(args, retained)...)
}

// retainScratch moves a scratch root aside so a later RemoveAll of the
// original path cannot delete it. A root already moved or gone is not an
// error.
func retainScratch(root string) (string, error) {
	retained := root + ".cleanup-failed"
	if err := os.Rename(root, retained); err != nil && !os.IsNotExist(err) {
		return retained, err
	}
	return retained, nil
}

// claudePurgeFoundNothing recognizes only a purge that ran to completion and
// exited nonzero with its "no project state" diagnostic. A timeout, a signal
// or a WaitDelay expiry is never "nothing to purge", whatever it printed.
func claudePurgeFoundNothing(output []byte, err error) bool {
	var exit *exec.ExitError
	if err == nil || errors.Is(err, exec.ErrWaitDelay) || !errors.As(err, &exit) || !exit.Exited() || exit.ExitCode() == 0 {
		return false
	}
	return bytes.Contains(output, []byte("No Claude Code project state found"))
}

// finishOwnedRun removes a run folder the test created, unless the test
// failed, in which case the folder is kept as evidence.
func finishOwnedRun(path string, failed bool) (kept bool, err error) {
	if failed {
		return true, nil
	}
	return false, os.RemoveAll(path)
}

// summarizeOpenCodeEvents renders one short line per event for a failure
// message: type, tool, nested plugin calls with their status, and any error.
// It is lenient and never evidence.
func summarizeOpenCodeEvents(output []byte) string {
	var summary bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		var event struct {
			Type      string          `json:"type"`
			Timestamp int64           `json:"timestamp"`
			Error     json.RawMessage `json:"error"`
			Part      struct {
				Tool  string `json:"tool"`
				Text  string `json:"text"`
				State struct {
					Status   string `json:"status"`
					Output   string `json:"output"`
					Metadata struct {
						Metadata struct {
							ToolCalls []struct{ Tool, Status string } `json:"toolCalls"`
						} `json:"metadata"`
					} `json:"metadata"`
				} `json:"state"`
			} `json:"part"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			fmt.Fprintf(&summary, "  [undecodable %d bytes]\n", len(scanner.Bytes()))
			continue
		}
		line := fmt.Sprintf("  %d %s", event.Timestamp, event.Type)
		switch event.Type {
		case "tool_use":
			line += " " + event.Part.Tool + " " + event.Part.State.Status
			for _, call := range event.Part.State.Metadata.Metadata.ToolCalls {
				line += " [" + call.Tool + ":" + call.Status + "]"
			}
			line += fmt.Sprintf(" output=%.160q", event.Part.State.Output)
		case "text":
			line += fmt.Sprintf(" %.160q", event.Part.Text)
		case "error":
			line += fmt.Sprintf(" %.300s", event.Error)
		}
		summary.WriteString(line + "\n")
	}
	return summary.String()
}

// readInputReceiptForDelivery reads, read-only, the finish receipt of the
// native input that currently carries one delivery. It is private-room
// evidence; the public delivery view does not retain the native route.
func readInputReceiptForDelivery(t *testing.T, projectPath, deliveryID string) []byte {
	t.Helper()
	database, err := sql.Open("sqlite", "file:"+filepath.Join(projectPath, ".teamup", "data", "room.sqlite3")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := currentInputReceipt(ctx, database, deliveryID)
	if err != nil {
		t.Fatalf("read the input receipt for delivery %s: %v", deliveryID, err)
	}
	return receipt
}

// currentInputReceipt selects the receipt of the delivery's current input,
// never an earlier input it was handed back from, and requires that input to
// be associated with the delivery. A missing current input or receipt fails
// closed.
func currentInputReceipt(ctx context.Context, database *sql.DB, deliveryID string) ([]byte, error) {
	var receipt sql.NullString
	err := database.QueryRowContext(ctx, `SELECT i.receipt_json FROM deliveries d
		JOIN delivery_inputs i ON i.input_id = d.current_input_id
		JOIN delivery_input_deliveries a ON a.input_id = i.input_id AND a.delivery_id = d.delivery_id
		WHERE d.delivery_id = ?`, deliveryID).Scan(&receipt)
	if err != nil {
		return nil, err
	}
	if !receipt.Valid || receipt.String == "" {
		return nil, fmt.Errorf("the current input of delivery %s has no receipt", deliveryID)
	}
	return []byte(receipt.String), nil
}

// checkAppliedSteerReceipt accepts only a receipt for an applied native
// steer: the OpenCode bridge records boundary "steered" (or
// "interrupted_and_accepted") with an applied priority result only after
// OpenCode reported inbox.delivered for the exact native message. A queue
// route, an unknown outcome, or a missing receipt is not steer evidence.
func checkAppliedSteerReceipt(receipt []byte) error {
	var decoded struct {
		Outcome           string  `json:"outcome"`
		Boundary          string  `json:"boundary"`
		NativeCorrelation *string `json:"native_correlation"`
		PriorityResult    *struct {
			Action  string `json:"action"`
			Outcome string `json:"outcome"`
		} `json:"priority_result"`
	}
	if len(receipt) == 0 || json.Unmarshal(receipt, &decoded) != nil {
		return fmt.Errorf("no decodable input receipt: %q", receipt)
	}
	steered := decoded.Boundary == "steered" && decoded.PriorityResult != nil && decoded.PriorityResult.Action == "steer"
	interrupted := decoded.Boundary == "interrupted_and_accepted" && decoded.PriorityResult != nil && decoded.PriorityResult.Action == "interrupt"
	if decoded.Outcome != "succeeded" || !(steered || interrupted) || decoded.PriorityResult.Outcome != "applied" ||
		decoded.NativeCorrelation == nil || !strings.HasPrefix(*decoded.NativeCorrelation, "msg_") {
		return fmt.Errorf("the input receipt is not an applied native steer: %s", receipt)
	}
	return nil
}

// errCreateRejected marks a create the server definitely rejected, so no
// session can exist. Any other create failure without a session ID is
// ambiguous.
var errCreateRejected = errors.New("create definitely rejected")

// createOwnedSession creates one native session and admits it to owned
// cleanup before any check of it runs, so a failed check never leaks it. A
// create that fails without a recoverable ID, and is not a definite
// rejection, may have created a session nobody owns: unknown is called so
// the caller can keep its evidence instead of claiming a clean teardown.
func createOwnedSession(create func() (string, error), own func(string), unknown func(error), check func(string) error) (string, error) {
	id, err := create()
	if id != "" {
		own(id)
	} else if err != nil && !errors.Is(err, errCreateRejected) {
		unknown(err)
	}
	if err != nil {
		return id, err
	}
	return id, check(id)
}

// checkOpenCodeSessionModel validates one GET /api/session/<id> response.
func checkOpenCodeSessionModel(status int, body []byte, sessionID, providerID, modelID string) error {
	var session struct {
		Data struct {
			ID    string `json:"id"`
			Model *struct {
				ID         string `json:"id"`
				ProviderID string `json:"providerID"`
			} `json:"model"`
		} `json:"data"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &session) != nil || session.Data.ID != sessionID ||
		session.Data.Model == nil || session.Data.Model.ProviderID != providerID || session.Data.Model.ID != modelID {
		return fmt.Errorf("OpenCode session %s does not record model %s/%s: status=%d %.2000s", sessionID, providerID, modelID, status, body)
	}
	return nil
}

// checkOpenCodeTurnsModel validates one GET /api/session/<id>/message
// response: at least one assistant turn, and every one on the pinned model.
func checkOpenCodeTurnsModel(status int, body []byte, providerID, modelID string) error {
	var page struct {
		Data []struct {
			Type  string `json:"type"`
			Model *struct {
				ID         string `json:"id"`
				ProviderID string `json:"providerID"`
			} `json:"model"`
		} `json:"data"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &page) != nil {
		return fmt.Errorf("read OpenCode session messages: status=%d %.2000s", status, body)
	}
	turns := 0
	for _, message := range page.Data {
		if message.Type != "assistant" {
			continue
		}
		turns++
		if message.Model == nil || message.Model.ProviderID != providerID || message.Model.ID != modelID {
			return fmt.Errorf("an OpenCode turn ran on %+v, not %s/%s: %.2000s", message.Model, providerID, modelID, body)
		}
	}
	if turns == 0 {
		return fmt.Errorf("OpenCode session recorded no assistant turn: %.2000s", body)
	}
	return nil
}
