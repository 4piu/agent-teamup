//go:build codex_own_delivery

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A fake Codex executable records native queue calls and returns acceptance,
// refusal or uncertainty without making model calls.
//
// Run: go test -tags codex_own_delivery -count=1 -timeout 30m -run '^TestCodexOwnDelivery' -v ./cmd/teamup-core

const codexOwnSubject = "123e4567-e89b-12d3-a456-4266141740c4"

var codexOwnHeader = regexp.MustCompile(`^Teamup mail(: (1 message|\d+ messages))? · batch (bat_[0-9a-z]{26})\n`)

// codexOwnRoom is one project with a Codex own-session connector driven through
// MCP, a fake codex that records every call, and the member it joined as.
type codexOwnRoom struct {
	t        *testing.T
	harness  *runtimeHarness
	project  string
	roomID   string
	calls    string // the fake's call directory
	binary   string
	rollout  string
	ordinal  int
	command  *exec.Cmd
	client   *mcp.ClientSession
	stderr   []*codexWakeTraceBuffer // one per connector process
	member   string
	channel  string
	settings map[string]int64
}

// fakeCodex records each call as call-<n>.args (one argument per line except
// the message), call-<n>.argc and call-<n>.msg (the --message argument, byte
// for byte), and answers by the mode file: accept, refuse (an empty stderr
// line first), silent (exit 3, no stderr), noline or hang.
const fakeCodex = `#!/bin/sh
dir=%q
# The mode is read before the call is published, so a test that changes the
# mode once it sees this call never changes how this call answers.
mode=$(cat "$dir/mode" 2>/dev/null || echo accept)
n=$(ls "$dir" | grep -c '\.args$')
n=$((n+1))
printf '%%s\n' "$1" "$2" "$3" "$4" > "$dir/call-$n.args.tmp"
echo $# > "$dir/call-$n.argc"
if [ "$1" = queue ]; then printf '%%s' "$5" > "$dir/call-$n.msg"; fi
echo $$ > "$dir/call-$n.pid"
mv "$dir/call-$n.args.tmp" "$dir/call-$n.args"
if [ "$1" != queue ]; then echo "fake codex: no $1" >&2; exit 64; fi
case "$mode" in
accept) printf 'Queued message q%%s for thread %%s.\n' "$n" "$3" ;;
refuse) echo "" >&2; echo "codex refused the fixture message" >&2; echo "second line" >&2; exit 2 ;;
silent) exit 3 ;;
noline) echo "fixture: nothing queued"; exit 0 ;;
hang) exec sleep 45 ;;
esac
`

func newCodexOwnRoom(t *testing.T, name string, settings map[string]int64) *codexOwnRoom {
	t.Helper()
	harness := newRuntimeHarness(t)
	// The harness stops an idle room after 200 ms; these cases wait on
	// windows and timeouts, so the room stays up for the whole case.
	harness.env = append(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=10m")
	r := &codexOwnRoom{t: t, harness: harness, settings: settings}
	r.project = harness.newProject(t, name)
	harness.deferDown(t, r.project)
	for key, value := range settings {
		setConfigInt(t, r.project, key, value)
	}
	writeCodexSessionMeta(t, harness, codexOwnSubject, `"exec"`)
	r.rollout = filepath.Join(harness.root, "home", ".codex", "sessions", "2026", "09", "20", "rollout-2026-09-20T00-00-00-"+codexOwnSubject+".jsonl")
	r.activity("task_started", "previous-turn")
	r.activity("task_complete", "previous-turn")
	r.calls = filepath.Join(harness.root, "codex-calls")
	if err := os.MkdirAll(r.calls, 0o700); err != nil {
		t.Fatal(err)
	}
	r.binary = filepath.Join(harness.root, "fake-codex")
	if err := os.WriteFile(r.binary, []byte(fmt.Sprintf(fakeCodex, r.calls)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.killHanging)
	t.Cleanup(r.dumpOnFailure)
	selected, err := project.Discover(context.Background(), r.project)
	if err != nil {
		t.Fatal(err)
	}
	r.roomID = selected.Binding.ProjectID
	r.start()
	joinCodexMCP(t, r.client, codexOwnSubject, "codex-own-join")
	r.member = r.memberID()
	r.channel = blackboxChannelID(t, harness, r.project, "global")
	return r
}

// start runs a fresh `connector codex mcp` process and binds it to the thread.
func (r *codexOwnRoom) start() {
	r.t.Helper()
	r.command = r.harness.command(r.project, []string{"CODEX_HOME=" + filepath.Join(r.harness.root, "home", ".codex")},
		"connector", "codex", "mcp", "--codex-bin", r.binary, "--expected-room-id", r.roomID)
	buffer := &codexWakeTraceBuffer{}
	r.command.Stderr = buffer
	r.stderr = append(r.stderr, buffer)
	r.client = connectCodexMCPCommand(r.t, r.command)
}

// kill ends the connector process at once (SIGKILL), as a crash does.
func (r *codexOwnRoom) kill() {
	r.t.Helper()
	if r.command == nil || r.command.Process == nil {
		r.t.Fatal("fixture precondition: no connector process to kill")
	}
	_ = r.command.Process.Kill()
	_ = r.client.Close()
}

// dumpOnFailure logs the evidence a failed case needs: each connector
// process's stderr, the connector log file and the codex calls.
func (r *codexOwnRoom) dumpOnFailure() {
	if !r.t.Failed() {
		return
	}
	for i, b := range r.stderr {
		r.t.Logf("connector process %d stderr:\n%s", i+1, b.snapshot())
	}
	if r.member != "" {
		data, err := os.ReadFile(filepath.Join(r.project, ".teamup", "logs", "connectors", r.member+".log"))
		r.t.Logf("connector log (%v):\n%s", err, data)
	}
	for _, c := range r.queueCalls() {
		r.t.Logf("codex call %d: argc %s args %q message %d bytes", c.n, c.argc, c.args, len(c.message))
	}
}

func (r *codexOwnRoom) killHanging() {
	files, _ := filepath.Glob(filepath.Join(r.calls, "call-*.pid"))
	for _, f := range files {
		data, _ := os.ReadFile(f)
		pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || pid <= 1 {
			continue
		}
		// Only the fake's own `exec sleep 45` is killed, never a reused PID.
		if cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && strings.HasPrefix(string(cmdline), "sleep\x0045") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func (r *codexOwnRoom) setMode(mode string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.calls, "mode"), []byte(mode), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *codexOwnRoom) activity(kind, turn string) {
	r.t.Helper()
	r.ordinal++
	file, err := os.OpenFile(r.rollout, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	line := fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":"event_msg","payload":{"type":%q,"turn_id":%q}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), r.ordinal, kind, turn)
	_, werr := file.WriteString(line)
	cerr := file.Close()
	if werr != nil || cerr != nil {
		r.t.Fatalf("append rollout: %v %v", werr, cerr)
	}
}

func (r *codexOwnRoom) memberID() string {
	r.t.Helper()
	var roster struct {
		Members []struct {
			ID   string `json:"id"`
			Name string `json:"display_name"`
		}
	}
	if err := json.Unmarshal([]byte(r.harness.mustRun(r.t, r.project, "members", "--json")), &roster); err != nil {
		r.t.Fatal(err)
	}
	for _, m := range roster.Members {
		if m.Name == "Codex "+codexOwnSubject[:8] {
			return m.ID
		}
	}
	r.t.Fatal("fixture precondition: the Codex member is not listed")
	return ""
}

// busy starts a native turn and waits until the room shows the member busy.
func (r *codexOwnRoom) busy() {
	r.t.Helper()
	r.activity("task_started", "codex-turn")
	r.waitActivity("busy")
}

func (r *codexOwnRoom) idle() {
	r.t.Helper()
	r.activity("task_complete", "codex-turn")
	r.waitActivity("idle")
}

func (r *codexOwnRoom) waitActivity(want string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var current struct {
			Members []struct {
				ID       string `json:"id"`
				Activity struct {
					Status     string `json:"status"`
					Historical bool   `json:"historical"`
				} `json:"activity"`
			}
		}
		data := r.harness.mustRun(r.t, r.project, "members", "--json")
		if err := json.Unmarshal([]byte(data), &current); err != nil {
			r.t.Fatal(err)
		}
		for _, m := range current.Members {
			if m.ID == r.member && m.Activity.Status == want && !m.Activity.Historical {
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("fixture precondition: the member is not shown %s: %s", want, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *codexOwnRoom) send(text, priority string) string {
	r.t.Helper()
	args := []string{"send", "--channel", r.channel, "--to", r.member, "--text", text, "--json"}
	if priority != "" {
		args = append(args, "--priority", priority)
	}
	return decodeBlackboxAdmission(r.t, r.harness.mustRun(r.t, r.project, args...), r.member).Message.ID
}

type codexOwnCall struct {
	n       int
	argc    string
	args    []string
	message string
}

// queueCalls returns every recorded call in order.
func (r *codexOwnRoom) queueCalls() []codexOwnCall {
	r.t.Helper()
	files, _ := filepath.Glob(filepath.Join(r.calls, "call-*.args"))
	var out []codexOwnCall
	for _, f := range files {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "call-"), ".args"))
		if err != nil {
			continue
		}
		data, _ := os.ReadFile(f)
		msg, _ := os.ReadFile(filepath.Join(r.calls, fmt.Sprintf("call-%d.msg", n)))
		argc, _ := os.ReadFile(filepath.Join(r.calls, fmt.Sprintf("call-%d.argc", n)))
		out = append(out, codexOwnCall{n: n, argc: strings.TrimSpace(string(argc)), args: strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), message: string(msg)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].n < out[j].n })
	return out
}

func (r *codexOwnRoom) waitCalls(n int, within time.Duration) []codexOwnCall {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		if calls := r.queueCalls(); len(calls) >= n {
			return calls
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("want %d codex call(s) within %s, got %d", n, within, len(r.queueCalls()))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// checkHandOver asserts the exact hand-over: `codex queue --thread <thread
// id> --message <prompt>` with the formatted mail prompt as one argument. It returns
// the batch ID.
func (r *codexOwnRoom) checkHandOver(c codexOwnCall) string {
	r.t.Helper()
	if c.argc != "5" || len(c.args) < 4 || c.args[0] != "queue" || c.args[1] != "--thread" || c.args[2] != codexOwnSubject || c.args[3] != "--message" {
		r.t.Fatalf("call %d: want exactly `codex queue --thread %s --message <prompt>` (5 arguments), got %s arguments %q", c.n, codexOwnSubject, c.argc, c.args)
	}
	m := codexOwnHeader.FindStringSubmatch(c.message)
	if m == nil {
		r.t.Fatalf("call %d: the --message argument is not a formatted mail prompt: %.300q", c.n, c.message)
	}
	return m[3]
}

func (r *codexOwnRoom) seen(id string) bool {
	r.t.Helper()
	return blackboxSeen(r.t, r.harness, r.project, id, r.member)
}

func (r *codexOwnRoom) waitSeen(id string, within time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for !r.seen(id) {
		if time.Now().After(deadline) {
			r.t.Fatalf("%s is not Seen %s after its accepted landing", id, within)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// diagnostics returns the texts of the connector's log lines
// (<project>/.teamup/logs/connectors/<member_id>.log, `<RFC 3339 UTC time with
// milliseconds> <text>`, mode 0600), failing on a line of the wrong shape.
var codexOwnDiagLine = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z) (.+)$`)

func (r *codexOwnRoom) diagnostics() []string {
	r.t.Helper()
	path := filepath.Join(r.project, ".teamup", "logs", "connectors", r.member+".log")
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if info.Mode().Perm() != 0o600 {
		r.t.Errorf("%s has mode %v, want 0600", path, info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		m := codexOwnDiagLine.FindStringSubmatch(line)
		if m == nil {
			r.t.Errorf("diagnostics line is not `<RFC 3339 UTC time> <text>`: %q", line)
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, m[1]); err != nil {
			r.t.Errorf("diagnostics time %q is not RFC 3339: %v", m[1], err)
		}
		out = append(out, m[2])
	}
	return out
}

// waitDiagnostic waits for a connector log line matching re.
func (r *codexOwnRoom) waitDiagnostic(re *regexp.Regexp, within time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, line := range r.diagnostics() {
			if re.MatchString(line) {
				r.checkStderr(line)
				return
			}
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no diagnostics line matching %q within %s; lines: %q", re, within, r.diagnostics())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// checkStderr asserts diagnostic output on stderr: the diagnostic text is
// also written to a connector process's stderr.
func (r *codexOwnRoom) checkStderr(text string) {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, b := range r.stderr {
			for _, line := range strings.Split(b.snapshot(), "\n") {
				if m := codexOwnDiagLine.FindStringSubmatch(line); m != nil && m[2] == text {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			r.t.Errorf("diagnostics line %q is not on the connector's stderr as `<time> <text>`", text)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// tool calls one of the connector's tools for the thread and returns its text.
func (r *codexOwnRoom) tool(name string, arguments map[string]any) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := r.client.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": codexOwnSubject}, Arguments: arguments})
	if err != nil || result == nil || result.IsError {
		r.t.Fatalf("%s: %+v %v", name, result, err)
	}
	return externalMailboxMCPText(r.t, result)
}

// status returns the text of the status tool.
func (r *codexOwnRoom) status() string { return r.tool("status", map[string]any{}) }

// sendAPI sends a normal message as the operator through POST /v1/messages,
// for texts over the CLI's 64 KiB --text bound.
func (r *codexOwnRoom) sendAPI(text string) string {
	r.t.Helper()
	api := newExternalAPIClient(externalStatus(r.t, r.harness, r.project).SocketPath)
	// An operator session as the CLI opens one (internal/cli/chat_client.go).
	code, data := api.request(r.t, "POST", "/v1/sessions/operator", fmt.Sprintf(`{"attach_human":true,"connector_protocol":%d}`, connectorprotocol.Current()), "", nil)
	var session struct {
		Handle string `json:"session_handle"`
	}
	if code != 201 || json.Unmarshal(data, &session) != nil || session.Handle == "" {
		r.t.Fatalf("fixture precondition: operator session: %d %.300s", code, data)
	}
	operator := session.Handle
	body, err := json.Marshal(map[string]any{"channel_id": r.channel, "recipient_member_ids": []string{r.member}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": text}})
	if err != nil {
		r.t.Fatal(err)
	}
	code, data = api.request(r.t, "POST", "/v1/messages", string(body), operator, map[string]string{"Idempotency-Key": fmt.Sprintf("codex-own-%d", time.Now().UnixNano())})
	var sent struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if code != 201 || json.Unmarshal(data, &sent) != nil || sent.Message.ID == "" {
		r.t.Fatalf("fixture precondition: API send: %d %.300s", code, data)
	}
	return sent.Message.ID
}

func countCalls(calls []codexOwnCall, part string) int {
	n := 0
	for _, c := range calls {
		n += strings.Count(c.message, part)
	}
	return n
}

// ---- cases ------------------------------------------------------------------

// Two normal messages 2 s
// apart while Codex is idle: one `codex queue` call at the first + 5 s (±1 s)
// holding both oldest first; accepted by `Queued message <id>`, so both Seen.
func TestCodexOwnDeliveryLandsNormalMailWhileIdle(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-idle-batch", map[string]int64{"normal_delay_ms": 5000})
	start := time.Now()
	a := r.send("idle-batch-first", "")
	time.Sleep(2 * time.Second)
	b := r.send("idle-batch-second", "")
	calls := r.waitCalls(1, 15*time.Second)
	if took := time.Since(start); took < 4*time.Second || took > 7*time.Second {
		t.Errorf("the landing came %s after the first message, want 5 s (±1 s)", took)
	}
	r.checkHandOver(calls[0])
	msg := calls[0].message
	if !strings.HasPrefix(msg, "Teamup mail: 2 messages · batch ") {
		t.Errorf("want one landing holding both: %.300q", msg)
	}
	if i, j := strings.Index(msg, "idle-batch-first"), strings.Index(msg, "idle-batch-second"); i < 0 || j < 0 || i > j {
		t.Errorf("both messages, oldest first: %.600q", msg)
	}
	r.waitSeen(a, 10*time.Second)
	r.waitSeen(b, 10*time.Second)
	time.Sleep(4 * time.Second)
	if n := len(r.queueCalls()); n != 1 {
		t.Errorf("exactly one hand-over, got %d calls", n)
	}
}

// For a busy session, the route is Codex's native queue, so a
// due landing is handed over at once while Codex is busy (no wait for the
// turn to end), and accepted.
func TestCodexOwnDeliveryBusyNormalHandedAtOnce(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-busy", map[string]int64{"normal_delay_ms": 1000})
	r.busy()
	start := time.Now()
	id := r.send("codex-busy-normal", "")
	calls := r.waitCalls(1, 6*time.Second)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("a due landing on a native-queue route must be handed over at once while busy; took %s", took)
	}
	r.checkHandOver(calls[0])
	if !strings.Contains(calls[0].message, "codex-busy-normal") {
		t.Errorf("the landing lacks the message: %.300q", calls[0].message)
	}
	r.waitSeen(id, 10*time.Second)
}

// Urgent mail is handed over at once through the queue; no steer on this
// route: every call the connector makes to codex is the queue hand-over.
func TestCodexOwnDeliveryBusyUrgentQueuedNoSteer(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-urgent", map[string]int64{"normal_delay_ms": 60000})
	r.busy()
	start := time.Now()
	r.send("codex-busy-urgent", "urgent")
	calls := r.waitCalls(1, 5*time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("urgent mail while busy must be handed over at once; took %s", took)
	}
	r.checkHandOver(calls[0])
	if !strings.Contains(calls[0].message, " · PRIORITY") {
		t.Errorf("the urgent item line carries PRIORITY: %.300q", calls[0].message)
	}
	time.Sleep(3 * time.Second)
	for _, c := range r.queueCalls() {
		if len(c.args) == 0 || c.args[0] != "queue" {
			t.Errorf("only `codex queue` is called on this route (no steer); call %d was %q", c.n, c.args)
		}
	}
}

// normal mail waiting, then one urgent: one hand-over
// within 1 s (2 s allowed for the send) holding all of it.
func TestCodexOwnDeliveryUrgentMailTakesWaitingMail(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-urgent-with-waiting-mail", map[string]int64{"normal_delay_ms": 60000})
	r.send("waiting-batch-normal-1", "")
	r.send("waiting-batch-normal-2", "")
	time.Sleep(1500 * time.Millisecond)
	if n := len(r.queueCalls()); n != 0 {
		t.Fatalf("normal mail was handed over before its window closed (%d calls)", n)
	}
	start := time.Now()
	r.send("waiting-batch-urgent", "urgent")
	calls := r.waitCalls(1, 5*time.Second)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("urgent mail was handed over after %s, want under 1 s", took)
	}
	r.checkHandOver(calls[0])
	for _, want := range []string{"waiting-batch-normal-1", "waiting-batch-normal-2", "waiting-batch-urgent"} {
		if !strings.Contains(calls[0].message, want) {
			t.Errorf("the urgent landing takes everything waiting; %s missing", want)
		}
	}
}

// A non-zero exit
// with stderr, a non-zero exit with empty stderr, and exit 0 without the
// `Queued message ` line: refused, nothing Seen, the batch cleared and
// re-planned, so the same message lands again under a new batch ID and is
// accepted once; each with its exact diagnostic text.
func TestCodexOwnDeliveryRefused(t *testing.T) {
	texts := map[string]string{
		"refuse": "Codex didn't accept the mail: codex refused the fixture message.",
		"silent": "Codex didn't accept the mail (exit 3).",
		"noline": "Codex didn't confirm the mail was queued.",
	}
	for _, mode := range []string{"refuse", "silent", "noline"} {
		t.Run(mode, func(t *testing.T) {
			r := newCodexOwnRoom(t, "codex-own-"+mode, map[string]int64{"normal_delay_ms": 1000})
			r.setMode(mode)
			id := r.send("codex-refused-"+mode, "")
			first := r.waitCalls(1, 10*time.Second)[0]
			refusedBatch := r.checkHandOver(first)
			time.Sleep(time.Second)
			if r.seen(id) {
				t.Fatalf("a refused hand-over must leave the message unseen")
			}
			r.setMode("accept")
			calls := r.waitCalls(2, 60*time.Second)
			last := calls[len(calls)-1]
			batch := r.checkHandOver(last)
			if batch == refusedBatch || !strings.Contains(last.message, "codex-refused-"+mode) {
				t.Errorf("the re-planned landing carries the same message under a new batch ID (was %s, now %s)", refusedBatch, batch)
			}
			r.waitSeen(id, 10*time.Second)
			n := len(r.queueCalls())
			time.Sleep(4 * time.Second)
			if m := len(r.queueCalls()); m != n {
				t.Errorf("nothing repeats after the accepted landing: %d more calls", m-n)
			}
			r.waitDiagnostic(regexp.MustCompile("^"+regexp.QuoteMeta(texts[mode])+"$"), 5*time.Second)
		})
	}
}

// The 30 s uncertainty bound: the call hangs past 30 s: uncertain; no
// restart check, so the same batch lands again (same messages, new batch ID),
// and the message is Seen only after an accepted hand-over.
func TestCodexOwnDeliveryUncertainTimeout(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-timeout", map[string]int64{"normal_delay_ms": 1000})
	r.setMode("hang")
	id := r.send("codex-uncertain-timeout", "")
	first := r.waitCalls(1, 10*time.Second)[0]
	started := time.Now()
	hungBatch := r.checkHandOver(first)
	r.setMode("accept")
	r.waitDiagnostic(regexp.MustCompile(`^Codex didn't answer within 30 s; the mail will be handed over again\.$`), 45*time.Second)
	calls := r.waitCalls(2, 90*time.Second)
	// The next hand-over is spaced from the start of
	// the uncertain one, so after the 30 s wait (at least the 30 s default
	// fetch_interval_ms) it follows at once, not a further interval later.
	if took := time.Since(started); took < 29*time.Second {
		t.Errorf("the hand-over was abandoned after %s, before the 30 s bound", took)
	} else if took > 36*time.Second {
		t.Errorf("after the 30 s uncertain wait the same messages land again at once, took %s", took)
	}
	batch := r.checkHandOver(calls[1])
	if batch == hungBatch || !strings.Contains(calls[1].message, "codex-uncertain-timeout") {
		t.Errorf("after an uncertain hand-over the same messages land again under a new batch ID (was %s, now %s)", hungBatch, batch)
	}
	r.waitSeen(id, 10*time.Second)
}

// An exec failure is refused, never uncertain: `Codex couldn't
// be started: <error>.` in diagnostics, the batch cleared and re-planned, so
// the mail lands once codex can be started.
func TestCodexOwnDeliveryRefusedCannotStart(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-nostart", map[string]int64{"normal_delay_ms": 1000, "fetch_interval_ms": 2000})
	if err := os.Chmod(r.binary, 0o600); err != nil {
		t.Fatal(err)
	}
	id := r.send("codex-uncertain-nostart", "")
	time.Sleep(5 * time.Second)
	if n := len(r.queueCalls()); n != 0 {
		t.Fatalf("fixture precondition: the fake ran while not executable (%d calls)", n)
	}
	if r.seen(id) {
		t.Fatal("a hand-over that never started must leave the message unseen")
	}
	r.waitDiagnostic(regexp.MustCompile(`^Codex couldn't be started: .+\.$`), 5*time.Second)
	if err := os.Chmod(r.binary, 0o700); err != nil {
		t.Fatal(err)
	}
	calls := r.waitCalls(1, 60*time.Second)
	r.checkHandOver(calls[0])
	if !strings.Contains(calls[0].message, "codex-uncertain-nostart") {
		t.Errorf("the mail lands once codex starts: %.300q", calls[0].message)
	}
	r.waitSeen(id, 10*time.Second)
}

// Capacity is 131 071 bytes of prompt. With four
// 60 000-byte messages, the hand-over's --message argument stays within
// 131 071 bytes, holds the newest message and counts the rest.
// LANDWHOLE: the two land_* byte settings are removed, so they leave the
// settings, and the split diagnostic no longer exists (it is asserted absent).
func TestCodexOwnDeliveryCapacity(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-queue-capacity", map[string]int64{
		"normal_delay_ms": 3000, "max_message_bytes": 65536, "max_tool_result_bytes": 1 << 20,
	})
	filler := strings.Repeat("z", 60000-16)
	for i := 0; i < 4; i++ {
		r.send(fmt.Sprintf("cap-msg-%d-%s", i, filler), "")
	}
	calls := r.waitCalls(1, 20*time.Second)
	r.checkHandOver(calls[0])
	msg := calls[0].message
	if len(msg) > 131071 {
		t.Errorf("the --message argument is %d bytes, over the route's 131071-byte capacity", len(msg))
	}
	if !strings.Contains(msg, "cap-msg-3-") {
		t.Errorf("the newest message is shown")
	}
	if !regexp.MustCompile(`\d+ earlier messages? (is|are) waiting\. Read (it|them) with the inbox tool\.`).MatchString(msg) {
		t.Errorf("messages that do not fit are counted: %.400q", msg)
	}
	for _, l := range r.diagnostics() {
		if strings.Contains(l, "accepts at most") {
			t.Errorf("the split diagnostic no longer exists: %q", l)
		}
	}
}

// At the capacity boundary, a prompt of exactly 131 071 bytes is
// handed over whole; a message whose prompt would be 131 072 bytes is planned
// smaller (the argument stays within 131 071 bytes and the body is
// not shown whole). The prompt overhead is measured from an earlier landing.
func TestCodexOwnDeliveryCapacityBoundary(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-edge", map[string]int64{
		"normal_delay_ms": 1000, "max_message_bytes": 200000, "max_tool_result_bytes": 4 << 20,
	})
	// The first landing also carries the room's instruction line, so the
	// overhead is measured on a second landing, sent the same way as the
	// boundary messages.
	var overhead int
	for i, cal := range []string{"codex-edge-cal-1", "codex-edge-cal-2"} {
		calID := r.sendAPI(cal)
		c := r.waitCalls(i+1, 10*time.Second)[i]
		r.checkHandOver(c)
		overhead = len(c.message) - len(cal)
		r.waitSeen(calID, 10*time.Second)
	}
	for _, size := range []int{131071, 131072} {
		body := fmt.Sprintf("edge-%d-", size)
		body += strings.Repeat("e", size-overhead-len(body))
		before := len(r.queueCalls())
		r.sendAPI(body) // over the CLI's 64 KiB --text bound
		calls := r.waitCalls(before+1, 20*time.Second)
		msg := calls[before].message
		r.checkHandOver(calls[before])
		if size == 131071 {
			if !strings.Contains(msg, body) {
				t.Fatalf("a %d-byte prompt fits the capacity and is handed over whole; the body is not shown whole (argument %d bytes)", size, len(msg))
			}
			if len(msg) != size {
				t.Fatalf("fixture precondition: the prompt overhead changed between landings (%d bytes, want %d)", len(msg), size)
			}
			continue
		}
		if len(msg) > 131071 || strings.Contains(msg, body) {
			t.Errorf("a message whose prompt would be %d bytes is planned smaller: argument %d bytes, body shown whole %v", size, len(msg), strings.Contains(msg, body))
		}
		for _, l := range r.diagnostics() {
			if strings.Contains(l, "accepts at most") {
				t.Errorf("the split diagnostic no longer exists: %q", l)
			}
		}
	}
}

// the connector is killed with mail waiting and restarted:
// each message is handed over exactly once.
func TestCodexOwnDeliveryRestartWithMailWaiting(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-restart-with-waiting-mail", map[string]int64{"normal_delay_ms": 4000})
	r.send("restart-waiting-first", "")
	r.send("restart-waiting-second", "")
	time.Sleep(time.Second)
	r.kill()
	if n := len(r.queueCalls()); n != 0 {
		t.Fatalf("fixture precondition: the mail was handed over before the kill (%d calls)", n)
	}
	r.start()
	joinCodexMCP(t, r.client, codexOwnSubject, "codex-own-join")
	r.waitCalls(1, 30*time.Second)
	time.Sleep(6 * time.Second)
	calls := r.queueCalls()
	for _, want := range []string{"restart-waiting-first", "restart-waiting-second"} {
		if n := countCalls(calls, want); n != 1 {
			t.Errorf("%s must be handed over exactly once across the restart, got %d", want, n)
		}
	}
}

// the connector is killed while its hand-over is in flight
// (codex hangs): after restart exactly one more hand-over with the same
// message under a new batch ID (this route has no restart check), then none.
func TestCodexOwnDeliveryCrashDuringHandover(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-restart-with-in-flight-mail", map[string]int64{"normal_delay_ms": 1000})
	r.setMode("hang")
	id := r.send("restart-in-flight-mail", "")
	first := r.waitCalls(1, 10*time.Second)[0]
	inflight := r.checkHandOver(first)
	r.kill()
	r.killHanging()
	r.setMode("accept")
	r.start()
	joinCodexMCP(t, r.client, codexOwnSubject, "codex-own-join")
	calls := r.waitCalls(2, 30*time.Second)
	batch := r.checkHandOver(calls[1])
	if batch == inflight || !strings.Contains(calls[1].message, "restart-in-flight-mail") {
		t.Errorf("after a crash in flight, the same message lands again under a new batch ID (was %s, now %s)", inflight, batch)
	}
	r.waitSeen(id, 10*time.Second)
	time.Sleep(5 * time.Second)
	if n := len(r.queueCalls()); n != 2 {
		t.Errorf("exactly one more hand-over after the restart, got %d calls in all", n)
	}
}

// After two
// refusals, `status` shows `Recent problems:` then those diagnostic lines,
// newest first.
func TestCodexOwnDeliveryStatusRecentProblems(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-status", map[string]int64{"normal_delay_ms": 1000})
	r.setMode("silent")
	r.send("codex-status", "")
	r.waitCalls(1, 10*time.Second)
	older := "Codex didn't accept the mail (exit 3)."
	r.waitDiagnostic(regexp.MustCompile("^"+regexp.QuoteMeta(older)+"$"), 5*time.Second)
	r.setMode("noline")
	r.waitCalls(2, 60*time.Second)
	newer := "Codex didn't confirm the mail was queued."
	r.waitDiagnostic(regexp.MustCompile("^"+regexp.QuoteMeta(newer)+"$"), 5*time.Second)
	r.setMode("accept")
	text := r.status()
	_, after, ok := strings.Cut(text, "Recent problems:")
	if !ok {
		t.Fatalf("status lacks `Recent problems:`:\n%s", text)
	}
	i, j := strings.Index(after, newer), strings.Index(after, older)
	if i < 0 || j < 0 || i > j {
		t.Errorf("`Recent problems:` lists the last lines newest first; got:\n%s", after)
	}
}

// Seen follows a whole-item read.
// TestCodexNormalWakeAfterAcknowledgedHeldHintBlackBox and
// TestCodexBYOCNormalWakeAfterDroppedStaleHintBlackBox: mail the agent reads
// whole (message tool, which marks it Seen) before its window closes is never
// handed to codex; the next message is still handed over once; server.log
// holds no message body.
func TestCodexOwnDeliveryReadAheadNeverLands(t *testing.T) {
	r := newCodexOwnRoom(t, "codex-own-ahead", map[string]int64{"normal_delay_ms": 5000})
	first := r.send("codex-ahead-read-first", "")
	if text := r.tool("message", map[string]any{"id": first}); !strings.Contains(text, "codex-ahead-read-first") {
		t.Fatalf("fixture precondition: the message tool shows the whole body: %.300s", text)
	}
	time.Sleep(8 * time.Second)
	if n := len(r.queueCalls()); n != 0 {
		t.Fatalf("mail read whole before its landing must never be handed over; %d codex calls: %.300q", n, r.queueCalls()[0].message)
	}
	r.send("codex-ahead-next", "")
	calls := r.waitCalls(1, 15*time.Second)
	r.checkHandOver(calls[0])
	if !strings.Contains(calls[0].message, "codex-ahead-next") || strings.Contains(calls[0].message, "codex-ahead-read-first") {
		t.Errorf("the next message is handed over, without the one read ahead: %.400q", calls[0].message)
	}
	time.Sleep(4 * time.Second)
	if n := len(r.queueCalls()); n != 1 {
		t.Errorf("exactly one hand-over, got %d", n)
	}
	server, err := os.ReadFile(filepath.Join(r.project, ".teamup", "logs", "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(server), "codex-ahead-") {
		t.Errorf("server.log holds a message body")
	}
}
