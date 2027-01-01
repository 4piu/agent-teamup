//go:build linux

package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/google/uuid"
)

func TestLiveAntigravityManagedSmoke(t *testing.T) {
	app := openAntigravityShortApp(t, "TEAMUP_RUN_ANTIGRAVITY_MANAGED_LIVE")
	harness := newRuntimeHarness(t)
	project := harness.newProject(t, "managed")
	if !app.checkConversationGone(t, project, uuid.NewString()) {
		t.FailNow()
	}
	processes := filepath.Join(harness.root, "agy-processes")
	creates := filepath.Join(harness.root, "agy-creates.jsonl")
	launcher := app.managedLauncher(t, harness.root, project, processes, creates)
	var verifiedRemovedID string
	var createAttempted bool
	t.Cleanup(func() {
		err := antigravityCleanupCreatedConversations(creates, verifiedRemovedID, createAttempted, func(id string) {
			if _, err := app.run(project, 20*time.Second, "conversations", "clean", "--yes", id); err != nil {
				t.Logf("native cleanup returned %v for %s; checking absence", err, id)
			}
			app.checkConversationGone(t, project, id)
		})
		if err != nil {
			t.Errorf("managed native cleanup could not be fully verified: %v", err)
		}
		antigravityCheckProcesses(t, processes, false)
	})
	harness.deferDown(t, project)
	installScratchSessionManager(t, harness, project, launcher)
	// Keep the scratch room running while its managed host discovers models.
	harness.mustRun(t, project, "start")
	harness.mustRun(t, project, "plugin", "enable", "teamup.session-manager", "--json")
	roster := antigravityShortRoster(t, harness, project)
	var host string
	antigravityWait(t, "a host offering "+app.model, 45*time.Second, func() bool {
		hosts := antigravityDecode[struct {
			Hosts []struct {
				ID     string `json:"host_id"`
				Report struct {
					Adapters []struct {
						ID        string `json:"adapter"`
						Available bool   `json:"available"`
						Models    []struct {
							ID string `json:"model"`
						} `json:"models"`
					} `json:"adapters"`
				} `json:"report"`
			} `json:"hosts"`
		}](t, harness.mustRun(t, project, "agent", "hosts", "--json"))
		for _, candidate := range hosts.Hosts {
			for _, adapter := range candidate.Report.Adapters {
				if adapter.ID != "antigravity-acp" || !adapter.Available {
					continue
				}
				for _, model := range adapter.Models {
					if model.ID == app.model {
						host = candidate.ID
						return host != ""
					}
				}
			}
		}
		return false
	})

	const name = "Antigravity smoke worker"
	createAttempted = true
	created := antigravityDecode[struct {
		MemberID string `json:"member_id"`
	}](t, harness.mustRun(t, project, "agent", "create", "--host", host, "--template", "antigravity",
		"--folder", project, "--model", app.model, "--name", name, "--json"))
	memberID := created.MemberID
	if memberID == "" {
		t.Fatal("agent create did not return its member ID")
	}
	roster.agentID = memberID
	readAgent := func() antigravityManagedMember {
		return antigravityReadManagedMember(t, harness, project, memberID)
	}
	antigravityWait(t, "managed agent running and online", 120*time.Second, func() bool {
		member := readAgent()
		if member.Name != name || member.Worker == nil || member.Worker.State != "running" || member.Presence != "online" {
			return false
		}
		if member.Worker.Model != app.model {
			t.Fatalf("worker model = %q, want %q", member.Worker.Model, app.model)
		}
		return true
	})
	conversationID, err := antigravityManagedConversation(project, memberID)
	if err != nil {
		t.Fatalf("read worker native conversation: %v", err)
	}
	if err := antigravityVerifyManagedConversation(creates, conversationID); err != nil {
		t.Fatal(err)
	}
	t.Logf("worker %s running and online in native conversation %s", memberID, conversationID)

	const reply = "ANTIGRAVITY_MANAGED_REPLY"
	request := fmt.Sprintf("Read this Teamup message and use the Teamup send tool to reply to its message ID in the same channel and to the human sender. Use exactly %s as the reply text and agy-managed-smoke-reply as idempotency_key.", reply)
	admitted := antigravityShortSend(t, harness, project, roster, request)
	readHistory := func() []byte {
		return []byte(harness.mustRun(t, project, "history", "--limit", "20", "--json"))
	}
	antigravityWait(t, "worker reply to "+admitted.ID, 120*time.Second, func() bool {
		_, err := findLiveMessage(readHistory(), reply, memberID, roster.globalID, []string{roster.humanID}, &admitted.ID)
		return err == nil
	})
	harness.mustRun(t, project, "agent", "stop", memberID, "--json")
	antigravityWait(t, "managed agent stopped", 45*time.Second, func() bool {
		member := readAgent()
		return member.Worker != nil && member.Worker.State == "stopped"
	})
	if _, err := findLiveMessage(readHistory(), reply, memberID, roster.globalID, []string{roster.humanID}, &admitted.ID); err != nil {
		t.Fatalf("worker reply after stop: %v", err)
	}

	remove := antigravityDecode[chat.WorkerCommand](t, harness.mustRun(t, project, "agent", "remove", memberID, "--conversation", "delete", "--yes", "--json"))
	if remove.CommandID == "" || remove.MemberID != memberID || remove.Kind != "remove" {
		t.Fatalf("unexpected remove receipt: %+v", remove)
	}
	t.Logf("remove command %s admitted at %s with state %s", remove.CommandID, remove.CreatedAt.Format(time.RFC3339Nano), remove.State)
	antigravityWait(t, "native conversation deletion for "+remove.CommandID, 45*time.Second, func() bool {
		page := antigravityDecode[chat.WorkerCommandPage](t, harness.mustRun(t, project, "agent", "history", memberID, "--limit", "10", "--json"))
		for _, command := range page.Items {
			if command.CommandID != remove.CommandID {
				continue
			}
			switch command.State {
			case "refused", "failed":
				t.Fatalf("remove command %s %s: %s", command.CommandID, command.State, string(command.Result))
			case "done":
				var result struct {
					Type         string `json:"type"`
					Conversation string `json:"conversation"`
				}
				if err := json.Unmarshal(command.Result, &result); err != nil || result.Type != "remove" || result.Conversation != "deleted" {
					t.Fatalf("remove command %s result = %s, want deleted", command.CommandID, command.Result)
				}
				t.Logf("remove command %s completed at %s with result %s", command.CommandID, time.Now().UTC().Format(time.RFC3339Nano), command.Result)
				return true
			}
		}
		return false
	})
	antigravityWait(t, "managed agent removed", 45*time.Second, func() bool {
		member := readAgent()
		return member.ID == "" || member.Membership == "dismissed"
	})
	antigravityCheckProcesses(t, processes, true)
	if app.checkConversationGone(t, project, conversationID) {
		verifiedRemovedID = conversationID
	}
}

type antigravityManagedMember struct {
	ID         string `json:"id"`
	Name       string `json:"display_name"`
	Presence   string `json:"presence"`
	Membership string `json:"membership"`
	Worker     *struct {
		State string `json:"state"`
		Model string `json:"model"`
	} `json:"worker"`
}

func antigravityReadManagedMember(t *testing.T, harness *runtimeHarness, project, id string) antigravityManagedMember {
	t.Helper()
	page := antigravityDecode[struct {
		Members []antigravityManagedMember `json:"members"`
	}](t, harness.mustRun(t, project, "agent", "list", "--json"))
	for _, member := range page.Members {
		if member.ID == id {
			return member
		}
	}
	return antigravityManagedMember{}
}

func antigravityDecode[T any](t *testing.T, data string) T {
	t.Helper()
	var result T
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func antigravityWait(t *testing.T, description string, timeout time.Duration, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if check() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func antigravityManagedConversation(project, memberID string) (string, error) {
	location := url.URL{Scheme: "file", Path: filepath.Join(project, ".teamup", "data", "room.sqlite3"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return "", err
	}
	defer db.Close()
	var namespace, id string
	if err := db.QueryRow("SELECT connector_namespace, connector_subject_value FROM agent_members WHERE member_id = ?", memberID).Scan(&namespace, &id); err != nil {
		return "", err
	}
	if _, err := uuid.Parse(id); err != nil || namespace != "antigravity" {
		return "", fmt.Errorf("member %s has invalid Antigravity conversation identity", memberID)
	}
	return id, nil
}

func antigravityVerifyManagedConversation(path, boundID string) error {
	owned, err := antigravityCreatedConversations(path)
	if err != nil {
		return fmt.Errorf("verify native create receipt for worker conversation %s: %w", boundID, err)
	}
	if len(owned) != 1 || !owned[boundID] {
		return fmt.Errorf("native create receipt did not identify the worker conversation %s", boundID)
	}
	return nil
}

func antigravityCleanupCreatedConversations(path, verifiedRemovedID string, createAttempted bool, purge func(string)) error {
	owned, err := antigravityCreatedConversations(path)
	if createAttempted && len(owned) == 0 && err == nil {
		return errors.New("the worker create was attempted but no native conversation ID was recorded")
	}
	for id := range owned {
		if id == verifiedRemovedID {
			continue
		}
		if verifiedRemovedID != "" {
			err = errors.Join(err, fmt.Errorf("worker created an unexpected extra native conversation %s", id))
		}
		purge(id)
	}
	return err
}

func antigravityCreatedConversations(path string) (map[string]bool, error) {
	owned := make(map[string]bool)
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return owned, nil
	}
	if err != nil {
		return owned, err
	}
	defer file.Close()
	pending := make(map[string]bool)
	var receiptErrors []error
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var event struct {
			Request      string `json:"request"`
			Conversation string `json:"conversation"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil || event.Request == "" {
			receiptErrors = append(receiptErrors, errors.New("invalid native create observation"))
			continue
		}
		if event.Conversation == "" {
			pending[event.Request] = true
			continue
		}
		id, err := uuid.Parse(event.Conversation)
		if err != nil || id.String() != event.Conversation || !pending[event.Request] {
			receiptErrors = append(receiptErrors, fmt.Errorf("unverified native create response for request %s", event.Request))
			continue
		}
		owned[event.Conversation] = true
		delete(pending, event.Request)
	}
	if err := scanner.Err(); err != nil {
		receiptErrors = append(receiptErrors, err)
	}
	for request := range pending {
		receiptErrors = append(receiptErrors, fmt.Errorf("no conversation ID captured for native create request %s", request))
	}
	return owned, errors.Join(receiptErrors...)
}

func (app antigravityShortApp) managedLauncher(t *testing.T, root, project, processes, creates string) string {
	t.Helper()
	observer, err := filepath.Abs("testdata/antigravity-acp-observer.py")
	if err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\numask 077\n")
	// Record the process identity before exec. exec preserves it for agy.
	script.WriteString("start=$(awk '{print $22}' /proc/$$/stat)\n")
	fmt.Fprintf(&script, "printf '%%s %%s %%s\\n' \"$$\" \"$start\" \"${1:-none}\" >> %s\n", shellLiteral(processes))
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "XDG_CACHE_HOME", "DBUS_SESSION_BUS_ADDRESS"} {
		present := false
		for _, entry := range app.env {
			if value, ok := strings.CutPrefix(entry, key+"="); ok {
				fmt.Fprintf(&script, "export %s=%s\n", key, shellLiteral(value))
				present = true
				break
			}
		}
		if !present {
			fmt.Fprintf(&script, "unset %s\n", key)
		}
	}
	fmt.Fprintf(&script, "if [ \"${1:-}\" = acp ]; then exec %s %s %s %s %s %s; fi\n",
		shellLiteral(python), shellLiteral(observer), shellLiteral(app.binary), shellLiteral(project), shellLiteral(creates), shellLiteral(processes))
	fmt.Fprintf(&script, "exec %s \"$@\"\n", shellLiteral(app.binary))
	launcher := filepath.Join(root, "agy")
	if err := os.WriteFile(launcher, []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	return launcher
}

func antigravityCheckProcesses(t *testing.T, path string, requireWorker bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if !requireWorker && errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Error(err)
		return
	}
	var worker bool
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var pid int
		var ticks uint64
		var operation string
		if _, err := fmt.Sscanf(line, "%d %d %s", &pid, &ticks, &operation); err != nil || pid <= 0 || ticks == 0 {
			t.Errorf("invalid recorded agy process identity: %q", line)
			continue
		}
		worker = worker || operation == "acp-native"
		deadline := time.Now().Add(4 * time.Second)
		for {
			current, err := localruntime.ProcessStartTicks(pid)
			if errors.Is(err, os.ErrNotExist) || (err == nil && current != ticks) {
				t.Logf("agy %s process %d exited", operation, pid)
				break
			}
			if err != nil || time.Now().After(deadline) {
				t.Errorf("could not prove agy %s PID %d exited: %v", operation, pid, err)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if requireWorker && !worker {
		t.Error("no managed agy ACP process was recorded")
	}
}

func installScratchSessionManager(t *testing.T, harness *runtimeHarness, project, antigravityBinary string) {
	t.Helper()
	source := "../../plugins/session-manager"
	bundle := filepath.Join(harness.root, "manager")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"schemas", "config-defaults"} {
		if err := os.CopyFS(filepath.Join(bundle, dir), os.DirFS(filepath.Join(source, dir))); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
	build.Dir = source
	build.Env = append(harness.env, "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build scratch session manager: %v\n%s", err, out)
	}
	install := exec.Command(harness.entry, "install", bundle)
	install.Dir, install.Env = project, harness.env
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install scratch session manager: %v\n%s", err, out)
	}
	config, err := json.Marshal(map[string]string{"antigravity_binary": antigravityBinary, "claude_binary": "/bin/false",
		"codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".teamup", "config", "plugin.session-manager.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAntigravityCreateObservationsPreserveKnownIDsWhenCleanupIsUnverified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creates.jsonl")
	const known = "81a4d875-76bb-4a05-a978-1a02ba6b162c"
	const unowned = "bcb4b80e-c61e-4ab5-9031-d3c5f91a8257"
	records := `{"request":"10:1"}
{"request":"10:1","conversation":"` + known + `"}
{"request":"10:2"}
{"request":"10:3","conversation":"` + unowned + `"}
`
	if err := os.WriteFile(path, []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := antigravityCreatedConversations(path)
	if len(owned) != 1 || !owned[known] {
		t.Errorf("owned conversations = %v, want only %s", owned, known)
	}
	if err == nil || !strings.Contains(err.Error(), "no conversation ID captured for native create request 10:2") ||
		!strings.Contains(err.Error(), "unverified native create response for request 10:3") {
		t.Errorf("cleanup diagnostics = %v, want both unverified requests", err)
	}
}

func TestAntigravityManagedCleanupPurgesReceiptInsteadOfMismatchedBinding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "creates.jsonl")
	const captured = "81a4d875-76bb-4a05-a978-1a02ba6b162c"
	const bound = "bcb4b80e-c61e-4ab5-9031-d3c5f91a8257"
	receipts := `{"request":"10:1"}` + "\n" +
		`{"request":"10:1","conversation":"` + captured + `"}` + "\n"
	if err := os.WriteFile(path, []byte(receipts), 0600); err != nil {
		t.Fatal(err)
	}
	if err := antigravityVerifyManagedConversation(path, bound); err == nil {
		t.Fatal("room binding with a different native ID was accepted")
	}
	var purged []string
	if err := antigravityCleanupCreatedConversations(path, "", true, func(id string) {
		purged = append(purged, id)
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(purged, []string{captured}) {
		t.Errorf("cleanup called with %v, want only %s", purged, captured)
	}
}

func TestAntigravityACPObserverPreservesNativeExitWithInputOpen(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the ACP observer")
	}
	root := t.TempDir()
	native := filepath.Join(root, "fake-agy")
	creates := filepath.Join(root, "creates.jsonl")
	processes := filepath.Join(root, "processes")
	const conversation = "81a4d875-76bb-4a05-a978-1a02ba6b162c"
	const response = `{"jsonrpc":"2.0","id":1,"result":{"sessionId":"` + conversation + `"}}`
	script := "#!/bin/sh\nread -r request || exit 8\nprintf '%s\\n' '" + response + "'\nexit 7\n"
	if err := os.WriteFile(native, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, python, "testdata/antigravity-acp-observer.py", native, root, creates, processes)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	request, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]string{"cwd": root},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Leave the writer open until after the observer has exited.
	if _, err := input.Write(append(request, '\n')); err != nil {
		t.Fatal(err)
	}
	output, err := command.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("observer exit = %v, want native exit 7", err)
	}
	if string(output) != response+"\n" {
		t.Errorf("forwarded response = %q, want %q", output, response+"\n")
	}
	owned, err := antigravityCreatedConversations(creates)
	if err != nil || len(owned) != 1 || !owned[conversation] {
		t.Errorf("create receipts = %v, %v, want only %s", owned, err, conversation)
	}
	antigravityCheckProcesses(t, processes, true)
}
