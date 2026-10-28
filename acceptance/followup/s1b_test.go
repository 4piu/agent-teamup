//go:build acceptance

package followup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// --- shared helpers for the remaining S1 cases ------------------------------

// rawCall makes one request without touching the test, so goroutines may use
// it. The socket is resolved once by the caller.
func (f *fixture) rawCall(socket, handle, method, path string, body any) (int, string, error) {
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	req, _ := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "TeamupSession "+handle)
	if method != http.MethodGet {
		req.Header.Set("Idempotency-Key", fmt.Sprintf("fu-raw-%d-%d", time.Now().UnixNano(), atomic.AddUint64(&requestCounter, 1)))
	}
	resp, err := (&http.Client{Transport: transport, Timeout: actionTimeout}).Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out), nil
}

type burstResult struct {
	status int
	raw    string
	err    error
}

// burst runs n calls with at most width in flight and returns every result
// with the elapsed time. Width 1 keeps the calls in order.
func burst(n, width int, call func(i int) burstResult) ([]burstResult, time.Duration) {
	results := make([]burstResult, n)
	sem := make(chan struct{}, width)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			results[i] = call(i)
		}(i)
	}
	wg.Wait()
	return results, time.Since(start)
}

// requireNoRateRefusal fails when the burst missed the 5 s precondition, when
// any call was not a success, or when any answer carries rate wording.
func requireNoRateRefusal(t *testing.T, name string, results []burstResult, elapsed time.Duration) {
	t.Helper()
	if elapsed > 5*time.Second {
		t.Fatalf("PRECONDITION NOT MET: %s needed %s for %d calls; the case needs them inside 5 s", name, elapsed, len(results))
	}
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("%s call %d failed: %v", name, i, r.err)
		}
		if r.status < 200 || r.status > 299 {
			t.Fatalf("%s call %d refused: %d %s (no chat command may be refused for its rate)", name, i, r.status, r.raw)
		}
		if strings.Contains(r.raw, "retry_after") || strings.Contains(r.raw, "rate_limited") {
			t.Fatalf("%s call %d carries rate-limit wording: %s", name, i, r.raw)
		}
	}
}

func (f *fixture) projectID() string {
	f.t.Helper()
	var status struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil || status.ProjectID == "" {
		f.t.Fatalf("server status has no project_id: %v", err)
	}
	return status.ProjectID
}

// --- FUC-2c -------------------------------------------------------------------

// FUC-2c: no chat command is refused for its rate (F2, A6 item 6). The old
// limiter charged message creation, bridge creation and question-batch
// submits; reactions, agent status and acknowledge were never charged, so they
// are the unchanged arms. The charged arm that this room kind can drive is the
// question-batch submit: 200 submits from one member inside 5 s.
// (A bridge create needs a service session and is not driven here.)
func TestFUC2cOtherChatCommandsNeverRateRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	agentID := f.enroll("fuc2c", "FUC2c Agent")
	person := f.sender()
	channel := f.channelID(op)
	socket := f.socket()
	const n = 200

	// Setup: the person asks 200 one-question batches. Setup tolerates a
	// refusal by waiting, so that the case below fails on the submits and not
	// on the setup (the old limiter would also charge these creates).
	ids := make([]string, n)
	deadline := time.Now().Add(4 * time.Minute)
	for i := 0; i < n; i++ {
		body := map[string]any{
			"channel_id": channel, "recipient_member_ids": []string{agentID}, "priority": "normal",
			"content":        map[string]any{"format": "text/plain", "text": fmt.Sprintf("fuc2c-q-%03d", i)},
			"question_batch": map[string]any{"answerer_member_id": agentID, "questions": []map[string]any{{"id": "q", "prompt": "ok?"}}},
		}
		for {
			status, raw, err := f.rawCall(socket, person, http.MethodPost, "/v1/messages", body)
			if err == nil && status == http.StatusCreated {
				var out struct {
					Message struct {
						ID string `json:"id"`
					} `json:"message"`
				}
				_ = json.Unmarshal([]byte(raw), &out)
				ids[i] = out.Message.ID
				break
			}
			if err != nil || time.Now().After(deadline) || status != http.StatusTooManyRequests {
				t.Fatalf("fixture precondition: question batch %d: %d %s %v", i, status, raw, err)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}

	// The agent connects only now: a session left idle through a slow setup
	// would time out and answer 401.
	agent := f.connect("fuc2c", "FUC2c Agent", nil)
	if agent.Handle == "" {
		t.Fatalf("fixture precondition: agent connection refused: %d %s", agent.Result.Status, agent.Result.Body)
	}

	// Charged arm: 200 question-batch submits by one member.
	results, elapsed := burst(n, 16, func(i int) burstResult {
		status, raw, err := f.rawCall(socket, agent.Handle, http.MethodPost, "/v1/messages/"+ids[i]+"/question-batch:submit",
			map[string]any{"answers": []map[string]any{{"question_id": "q", "choice_ids": []string{}, "text": "yes"}}})
		return burstResult{status, raw, err}
	})
	requireNoRateRefusal(t, "question-batch submit", results, elapsed)

	// Unchanged arms (never charged): reactions add and remove, agent status,
	// acknowledge. They must stay unrefused for rate.
	results, elapsed = burst(n, 1, func(i int) burstResult {
		method := http.MethodPost
		if i%2 == 1 {
			method = http.MethodDelete
		}
		status, raw, err := f.rawCall(socket, agent.Handle, method, "/v1/messages/"+ids[0]+"/reactions", map[string]any{"emoji": "\U0001F44D"})
		return burstResult{status, raw, err}
	})
	requireNoRateRefusal(t, "reaction add/remove", results, elapsed)

	first := time.Now().UTC().Add(-30 * time.Second)
	results, elapsed = burst(n, 1, func(i int) burstResult {
		status, raw, err := f.rawCall(socket, agent.Handle, http.MethodPut, "/v1/session/agent-status", map[string]any{
			"status": "idle", "reason": nil, "observed_at": first.Add(time.Duration(i) * 10 * time.Millisecond).Format(time.RFC3339Nano),
			"native_support": map[string]any{"start": false, "queue": false, "steer": false, "interrupt": false},
		})
		return burstResult{status, raw, err}
	})
	requireNoRateRefusal(t, "agent status", results, elapsed)

	results, elapsed = burst(n, 16, func(i int) burstResult {
		status, raw, err := f.rawCall(socket, agent.Handle, http.MethodPost, "/v1/members/"+agentID+"/inbox:acknowledge", map[string]any{"ids": []string{ids[0]}})
		return burstResult{status, raw, err}
	})
	requireNoRateRefusal(t, "acknowledge", results, elapsed)
}

// --- FUC-2e -------------------------------------------------------------------

// FUC-2e: the 200-send burst repeats while `teamup backup` runs. No send
// fails, the backup succeeds, and the restored history is a gapless prefix of
// the source history (maps P3 B2).
func TestFUC2eSendsDuringBackup(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	to := f.enroll("fuc2e", "FUC2e Agent")
	person := f.sender()
	channel := f.channelID(op)
	const seed, n = 20, 200
	for i := 0; i < seed; i++ {
		f.post(person, channel, to, fmt.Sprintf("fuc2e-seed-%03d", i), nil)
	}
	projectID := f.projectID()
	socket := f.socket()

	type backupRun struct {
		out        string
		code       int
		path       string
		start, end time.Time
	}
	done := make(chan backupRun, 1)
	var sendEnd atomic.Int64
	go func() {
		time.Sleep(50 * time.Millisecond)
		r := backupRun{start: time.Now()}
		r.out, r.code, r.path = f.backup()
		r.end = time.Now()
		done <- r
	}()
	results, elapsed := burst(n, 16, func(i int) burstResult {
		m, status, _, raw, err := f.postAttempt(person, channel, to, fmt.Sprintf("fuc2e-%03d", i), nil, "")
		_ = m
		sendEnd.Store(time.Now().UnixNano())
		return burstResult{status, raw, err}
	})
	_ = socket
	run := <-done
	for i, r := range results {
		if r.err != nil || r.status != http.StatusCreated {
			t.Fatalf("send %d during backup: %d %s %v", i, r.status, r.raw, r.err)
		}
	}
	if run.code != 0 || run.path == "" {
		t.Fatalf("backup during the burst failed: exit %d\n%s", run.code, run.out)
	}
	if !run.start.Before(time.Unix(0, sendEnd.Load())) {
		t.Fatalf("PRECONDITION NOT MET: the backup began after the last send (%s burst); the case needs overlap", elapsed)
	}
	checkManifest(t, run.path, projectID)

	want, _, _ := f.listMessages(person, 50)
	if len(want) < seed+n {
		t.Fatalf("source history has %d messages, want at least %d", len(want), seed+n)
	}
	f.down()
	g := newFixture(t)
	restoreInto(t, run.path, g.teamup())
	g.up()
	got, _, _ := g.listMessages(g.sender(), 50)
	if len(got) < seed {
		t.Fatalf("restored history has %d messages, want at least the %d seeded before the burst", len(got), seed)
	}
	if len(got) > len(want) {
		t.Fatalf("restored history has %d messages, more than the source's %d", len(got), len(want))
	}
	for i := range got {
		if got[i].ID != want[i].ID || got[i].Text != want[i].Text {
			t.Fatalf("restored message %d is %+v, want %+v: the restored history must be a gapless prefix of the source", i+1, got[i], want[i])
		}
	}
}

// --- FUC-2f -------------------------------------------------------------------

// FUC-2f (command-line arm): after the burst, the client shows no "slow down"
// or retry wording. The connector and page arms need a connector and a
// browser and are not covered here.
func TestFUC2fCommandLineShowsNoRetryText(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	to := f.enroll("fuc2f", "FUC2f Agent")
	channel := f.channelID(op)
	const n = 60
	start := time.Now()
	var all strings.Builder
	for i := 0; i < n; i++ {
		out, code := f.sendCLI(channel, to, fmt.Sprintf("fuc2f-%03d", i))
		all.WriteString(out)
		if code != 0 {
			t.Fatalf("`teamup send` %d exited %d:\n%s", i, code, out)
		}
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("PRECONDITION NOT MET: %d command-line sends took %s", n, elapsed)
	}
	text := strings.ToLower(all.String() + readLogs(filepath.Join(f.teamup(), "logs")))
	for _, word := range []string{"slow down", "retry", "rate limit", "rate_limited", "too many"} {
		if strings.Contains(text, word) {
			t.Fatalf("a client or the log shows rate wording %q after the burst", word)
		}
	}
}

// --- FUC-7c -------------------------------------------------------------------

// FUC-7c: the backup covers the local host's database: the manifest lists it,
// every SHA-256 matches, and a restore starts without error.
func TestFUC7cBackupCoversHostDatabase(t *testing.T) {
	f := newFixture(t)
	dir := f.installSessionManager()
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	f.waitFor(actionTimeout, func() bool { return len(sqliteFiles(dir)) > 0 }, "the session-manager store under "+dir)
	projectID := f.projectID()
	out, code, path := f.backup()
	if code != 0 || path == "" {
		t.Fatalf("backup: exit %d\n%s", code, out)
	}
	checkManifest(t, path, projectID)
	var doc manifestDoc
	data, _ := os.ReadFile(filepath.Join(path, "manifest.json"))
	_ = json.Unmarshal(data, &doc)
	want := "data/plugins/" + sessionManagerID + "/session-manager.sqlite3"
	found := false
	for _, e := range doc.Files {
		if e.Path == want && e.Status == "ok" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the manifest does not list %s as ok:\n%s", want, data)
	}
	f.down()
	g := newFixture(t)
	restoreInto(t, path, g.teamup())
	g.up()
	if g.socket() == "" {
		t.Fatal("the restored room did not start")
	}
	restored, err := fileSHA(filepath.Join(g.teamup(), filepath.FromSlash(want)))
	if err != nil {
		t.Fatalf("the restored host database is missing: %v", err)
	}
	for _, e := range doc.Files {
		if e.Path == want && e.SHA256 != restored {
			t.Fatalf("restored host database sha256 %s differs from the manifest %s", restored, e.SHA256)
		}
	}
	if logs := strings.ToLower(readLogs(filepath.Join(g.teamup(), "logs"))); strings.Contains(logs, "error") && strings.Contains(logs, "session-manager") {
		t.Fatalf("the restored room logged an error naming the session manager:\n%s", logs)
	}
}

// --- FUC-7b (standalone-file arm) and FUC-7e ---------------------------------

const attachBinding = "bnd_0123456789abcdef0123456789abcdef"

// attachFixture builds the real session manager and lays out a descriptor
// registry next to a database path, with a private socket and a stand-in
// Codex executable that records how it was started.
type attachFixture struct {
	f      *fixture
	binary string
}

func (f *fixture) attachBinary() string {
	f.t.Helper()
	binary := filepath.Join(f.root, "teamup-session-manager")
	if _, err := os.Lstat(binary); err != nil {
		f.goBuild("plugins/session-manager", binary, "./cmd/teamup-session-manager")
	}
	return binary
}

// publishDescriptor writes a live descriptor for attachBinding into
// <databasePath>.runtime and returns the file the stand-in Codex writes when
// it runs. The listener stays open until the test ends.
func (f *fixture) publishDescriptor(databasePath, label string) string {
	f.t.Helper()
	dir, err := os.MkdirTemp("", "fu-att-")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	sock := filepath.Join(dir, "app.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = listener.Close() })
	_ = os.Chmod(sock, 0o600)
	info, err := os.Stat(sock)
	if err != nil {
		f.t.Fatal(err)
	}
	identity := info.Sys().(*syscall.Stat_t)
	device, inode := uint64(identity.Dev), identity.Ino
	record := filepath.Join(dir, "ran")
	codex := filepath.Join(dir, "codex")
	script := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" > %q\nexit 0\n", label, record)
	if err := os.WriteFile(codex, []byte(script), 0o700); err != nil {
		f.t.Fatal(err)
	}
	registry := databasePath + ".runtime"
	if err := os.MkdirAll(registry, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(registry, 0o700); err != nil {
		f.t.Fatal(err)
	}
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		f.t.Fatal(err)
	}
	descriptor := map[string]any{
		"format_version": 1, "binding_id": attachBinding, "generation": "0123456789abcdef0123456789abcdef",
		"manager_pid": os.Getpid(), "socket_path": sock, "socket_device": device, "socket_inode": inode,
		"codex_binary": codex, "codex_version": "test", "workspace": workspace,
	}
	data, _ := json.Marshal(descriptor)
	if err := os.WriteFile(filepath.Join(registry, attachBinding+".json"), append(data, '\n'), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return record
}

func (f *fixture) attach(config string) (string, int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.attachBinary(), "codex", "attach", "--config", config, "--binding", attachBinding)
	cmd.Env = f.env
	combined, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		code = -1
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
	}
	return string(combined), code
}

// FUC-7e: `codex attach` finds its descriptor beside the one database path
// (A13 D1): the active directory or a file inside it resolves to
// <active>/session-manager.sqlite3.runtime; any other location is refused.
func TestFUC7eCodexAttachUsesTheSingleDatabasePath(t *testing.T) {
	f := newFixture(t)
	active := f.installSessionManager()
	database := filepath.Join(active, "session-manager.sqlite3")
	ran := f.publishDescriptor(database, "active")

	for name, config := range map[string]string{
		"the active directory":      active,
		"a settings file inside it": filepath.Join(active, "session-manager.json"),
	} {
		if config != active {
			if err := os.WriteFile(config, []byte(`{"format_version":1,"profiles":{}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_ = os.Remove(ran)
		out, code := f.attach(config)
		if code != 0 {
			t.Fatalf("attach with --config %s (%s): exit %d, want 0:\n%s", config, name, code, out)
		}
		if got, _ := os.ReadFile(ran); !strings.Contains(string(got), "--remote unix://") {
			t.Fatalf("attach with %s did not start Codex with --remote unix://<socket>: %q", name, got)
		}
	}

	// Any other location is refused, even with a valid descriptor beside it.
	elsewhere := filepath.Join(f.root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	other := f.publishDescriptor(filepath.Join(elsewhere, "session-manager.sqlite3"), "elsewhere")
	if err := os.WriteFile(filepath.Join(elsewhere, "session-manager.json"), []byte(`{"format_version":1,"profiles":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := f.attach(filepath.Join(elsewhere, "session-manager.json"))
	if code == 0 {
		t.Fatalf("attach with a --config outside the canonical active directory succeeded:\n%s", out)
	}
	if _, err := os.Stat(other); err == nil {
		t.Fatal("attach started Codex from a descriptor outside the canonical active directory")
	}
}

// FUC-7b, standalone-file arm: a database-location key in session-manager.json
// cannot move the database. With state_path naming a second location that
// holds a live descriptor, attach must never use that location.
func TestFUC7bStatePathInSettingsFileIsNotHonoured(t *testing.T) {
	f := newFixture(t)
	active := f.installSessionManager()
	f.publishDescriptor(filepath.Join(active, "session-manager.sqlite3"), "active")
	elsewhere := filepath.Join(f.root, "relocated")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	relocated := f.publishDescriptor(filepath.Join(elsewhere, "moved.sqlite3"), "relocated")
	settings := filepath.Join(active, "session-manager.json")
	relative, err := filepath.Rel(active, filepath.Join(elsewhere, "moved.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"format_version":1,"state_path":%q,"profiles":{}}`+"\n", relative)
	if err := os.WriteFile(settings, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _ := f.attach(settings)
	if _, err := os.Stat(relocated); err == nil {
		t.Fatalf("attach honoured state_path from session-manager.json and used the relocated descriptor:\n%s", out)
	}
}

// --- FUC-8c -------------------------------------------------------------------

// FUC-8c (F11, A14): docs/recovery.md, in its backup section, states the
// local-host limit in these exact words. Read-only check.
func TestFUC8cBackupDocsStateTheLocalHostLimit(t *testing.T) {
	f := newFixture(t)
	data, err := os.ReadFile(filepath.Join(f.repoRoot(), "docs", "recovery.md"))
	if err != nil {
		t.Fatal(err)
	}
	const sentence = "A backup includes the databases of hosts running on this machine. A remote host is backed up by its own means."
	text := string(data)
	at := strings.Index(text, sentence)
	if at < 0 {
		t.Fatalf("docs/recovery.md does not contain the sentence %q", sentence)
	}
	heading := strings.LastIndex(text[:at], "\n#")
	if heading < 0 || !strings.Contains(strings.ToLower(text[heading:at]), "backup") {
		t.Fatalf("the sentence is not inside a backup section of docs/recovery.md")
	}
}

// --- FUC-2c bridge arm and FUC-2f connector arm ------------------------------

// FUC-2c, bridge-create arm: a service session creates 200 bridge messages
// inside 5 s; none is refused for its rate (F2, D3 to D5: the 429 goes from
// messages, bridge messages and question-batch submit).
func TestFUC2cBridgeCreateNeverRateRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.operator()
	to := f.enroll("fuc2c-bridge", "FUC2c Bridge Target")
	channel := f.channelID(op)
	cs := f.installChangeServiceWith("manifest-bridge.json")
	const n = 200
	name := "bridge001"
	data, _ := json.Marshal(map[string]any{"name": name, "count": n, "kind": "bridge", "channel": channel, "recipient": to})
	tmp := filepath.Join(cs.dir, "cmd", name+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(cs.dir, "cmd", name+".json")); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	f.waitFor(30*time.Second, func() bool {
		var err error
		raw, err = os.ReadFile(filepath.Join(cs.dir, "out", name+".json"))
		return err == nil
	}, "the fixture service's bridge answer")
	var out struct {
		Codes        map[string]int `json:"codes"`
		FirstRefusal string         `json:"first_refusal"`
		ElapsedMS    int64          `json:"elapsed_ms"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("bridge answer: %v\n%s", err, raw)
	}
	if out.ElapsedMS > 5000 {
		t.Fatalf("PRECONDITION NOT MET: %d bridge creates took %d ms; the case needs them inside 5 s", n, out.ElapsedMS)
	}
	if out.Codes["201"] != n {
		t.Fatalf("bridge creates: %v (want %d x 201); first refusal: %s", out.Codes, n, out.FirstRefusal)
	}
}

// FUC-2f, connector arm: a connector driven by a model-free host sends 60
// messages in a row; no tool result and no connector log shows slow-down or
// retry wording. (The page arm needs a browser and is not covered here.)
func TestFUC2fConnectorShowsNoRetryText(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	const session = "5a1c0de0-2f2f-4222-8333-944455566677"
	host := f.startClaude(session)
	host.join("fu-2f-join")
	channel := f.channelID(op)
	person := f.humanID(op)
	if person == "" {
		t.Fatal("fixture precondition: no human member id")
	}
	const n = 60
	start := time.Now()
	var all strings.Builder
	for i := 0; i < n; i++ {
		text, isErr := host.try("send", map[string]any{
			"session_id": session, "idempotency_key": fmt.Sprintf("fu-2f-%03d", i), "channel_id": channel,
			"recipient_member_ids": []string{person}, "text": fmt.Sprintf("fuc2f-%03d", i),
		})
		all.WriteString(text + "\n")
		if isErr {
			t.Fatalf("connector send %d returned an error result: %s", i, text)
		}
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("PRECONDITION NOT MET: %d connector sends took %s; the case needs them inside 5 s of rate", n, elapsed)
	}
	text := strings.ToLower(all.String() + host.log())
	for _, word := range []string{"slow down", "retry", "rate limit", "rate_limited", "too many"} {
		if strings.Contains(text, word) {
			t.Fatalf("a connector result or its log shows rate wording %q after the burst", word)
		}
	}
}
