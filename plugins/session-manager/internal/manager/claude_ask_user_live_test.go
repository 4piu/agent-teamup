package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// TestLiveClaudeManagedAsksUserByMessage pins UC-M7 end to end: a managed
// worker that needs the user's decision asks the human through a Teamup
// message (not a native ask tool), and the human's ordinary reply reaches it
// and completes the work.
func TestLiveClaudeManagedAsksUserByMessage(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_CLAUDE_MANAGER_LIVE") != "1" {
		t.Skip("set TEAMUP_RUN_CLAUDE_MANAGER_LIVE=1 to run the disposable managed Claude gate")
	}
	claudeBinary, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	originalEnvironment := os.Environ()
	root, pluginRoot := repositoryRoots(t)
	evidence := newRetainableLiveDirectory(t, "teamup-claude-ask-user-live.")
	artifacts := evidence.path
	teamupBinary := buildLiveBinary(t, root, "./cmd/teamup-core", filepath.Join(artifacts, "teamup"))
	managerBinary := buildLiveBinary(t, pluginRoot, "./cmd/teamup-session-manager", filepath.Join(artifacts, "teamup-session-manager"))

	workspace := filepath.Join(artifacts, "workspace")
	for _, directory := range []string{workspace, filepath.Join(artifacts, "config"), filepath.Join(artifacts, "data"), filepath.Join(artifacts, "state"), filepath.Join(artifacts, "run"), filepath.Join(artifacts, "manager-state")} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(artifacts, "config"),
		"XDG_DATA_HOME":   filepath.Join(artifacts, "data"),
		"XDG_STATE_HOME":  filepath.Join(artifacts, "state"),
		"XDG_RUNTIME_DIR": filepath.Join(artifacts, "run"),
	} {
		t.Setenv(name, value)
	}

	projectID, serviceClient := initializeAuthenticatedLiveProject(t, teamupBinary, workspace)
	t.Cleanup(serviceClient.Close)
	if output, commandErr := runLiveCommand(workspace, teamupBinary, "connector", "claude", "install"); commandErr != nil {
		t.Fatalf("authorize managed Claude connector: %v (%s)", commandErr, output)
	}
	t.Cleanup(func() {
		if t.Failed() {
			evidence.retain("test failed")
		}
		if _, downErr := runLiveCommand(workspace, teamupBinary, "server", "down", "--force"); downErr != nil {
			evidence.retain("Teamup server teardown failed")
			t.Errorf("stop disposable Claude project server; retained %s: %v", artifacts, downErr)
		}
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCleanup()
		command := exec.CommandContext(cleanupCtx, claudeBinary, "project", "purge", "--yes", workspace)
		command.Env = originalEnvironment
		if purgeErr := command.Run(); purgeErr != nil {
			evidence.retain("Claude project purge failed")
			t.Errorf("purge disposable Claude project; retained %s: %v", artifacts, purgeErr)
		}
	})

	statePath := filepath.Join(artifacts, "manager-state", "state.sqlite3")
	state, err := store.Open(context.Background(), statePath, projectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	document := config.Document{
		FormatVersion: config.FormatVersion, StatePath: statePath, Workspace: workspace,
		Profiles: map[string]config.Profile{"claude-live": {
			Adapter:   config.ClaudeAdapterID,
			Workspace: workspace, ClaudeBinary: claudeBinary, TeamupBinary: selectedLiveCoreBinary(workspace),
			Model: "haiku", ReasoningEffort: "low", Sandbox: "danger-full-access", ApprovalPolicy: "never",
		}},
	}
	claudeRuntime, err := NewLocalClaudeManagerRuntime(managerBinary, nil)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewMultiHarnessManager(state, document, &fakeRuntime{}, claudeRuntime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = manager.CloseOwned(closeCtx)
	})

	gateCtx, cancelGate := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancelGate()
	manager.SetControlOwnerClient(serviceClient)
	manager.SetPauseFenceClient(serviceClient)
	manager.SetServiceContextClient(serviceClient)
	if err = manager.InitializeServiceContext(gateCtx); err != nil {
		t.Fatal(err)
	}
	managed := successfulProjection(t, manager.Spawn(gateCtx, SpawnRequest{
		CommandID: "cmd_8123456789abcdefghjkmnpqrs", InputDigest: testDigest("claude-ask-user-spawn"),
		Input: operations.SpawnInput{HarnessID: "claude", ProfileID: "claude-live"},
	}))
	if managed.MemberID == nil {
		t.Fatalf("managed projection omitted the member: %+v", managed)
	}
	member := *managed.MemberID
	channelID := liveGlobalChannel(t, workspace, teamupBinary)

	// The task cannot be finished without the user's decision, and it gives
	// no hint about how to ask: the managed instruction must carry that.
	task := "Create a file named colour.txt in your working directory containing only the name of my favourite colour. You do not know my favourite colour."
	taskMessage := sendLiveMessage(t, workspace, teamupBinary, channelID, member, task, "claude-ask-user-task", "")
	human := taskMessage.Sender
	var question liveMessage
	waitForLiveEvidence(t, gateCtx, "worker question to the human as a Teamup message", func() bool {
		output, historyErr := runLiveCommand(workspace, teamupBinary, "chat", "history", "--sender", member, "--limit", "50", "--json")
		if historyErr != nil {
			return false
		}
		var found bool
		question, found = liveQuestionAfter([]byte(output), member, human, channelID, taskMessage.Sequence)
		return found
	})
	t.Logf("worker asked through Teamup (%s): %q", question.ID, question.Content.Text)
	if _, statErr := os.Stat(filepath.Join(workspace, "colour.txt")); statErr == nil {
		t.Fatal("worker wrote colour.txt before the user answered")
	}

	sendLiveMessage(t, workspace, teamupBinary, channelID, member, "Teal.", "claude-ask-user-answer", question.ID)
	waitForLiveEvidence(t, gateCtx, "worker used the user's answer", func() bool {
		data, readErr := os.ReadFile(filepath.Join(workspace, "colour.txt"))
		return readErr == nil && strings.Contains(strings.ToLower(string(data)), "teal")
	})
}

// liveQuestionAfter finds the worker's question in a chat history document:
// a message the worker sent after the task, in the task's channel, addressed
// to the human, that asks about the missing colour. An earlier READY or
// status line, or a message to anyone else, is not the question.
func liveQuestionAfter(history []byte, worker, human, channelID string, afterSequence int64) (liveMessage, bool) {
	var document struct {
		Messages []liveMessage `json:"messages"`
	}
	if json.Unmarshal(history, &document) != nil {
		return liveMessage{}, false
	}
	for _, message := range document.Messages {
		text := strings.ToLower(message.Content.Text)
		if message.Sender == worker && message.Sequence > afterSequence && message.ChannelID == channelID &&
			slices.Contains(message.Recipients, human) && strings.Contains(text, "colo") {
			return message, true
		}
	}
	return liveMessage{}, false
}

func TestLiveQuestionAfterRequiresALaterQuestionToTheHuman(t *testing.T) {
	const worker, human, other, channel = "mem_worker", "mem_human", "mem_other", "chn_global"
	message := func(sequence int64, sender, channelID, recipient, text string) map[string]any {
		return map[string]any{"id": fmt.Sprintf("msg_%d", sequence), "accepted_sequence": sequence, "sender_member_id": sender,
			"channel_id": channelID, "recipient_member_ids": []string{recipient}, "content": map[string]any{"text": text}}
	}
	history := func(messages ...map[string]any) []byte {
		encoded, _ := json.Marshal(map[string]any{"messages": messages})
		return encoded
	}
	const task = 5
	for name, test := range map[string]struct {
		history []byte
		want    string
	}{
		"question":        {history(message(6, worker, channel, human, "What is your favourite colour?")), "msg_6"},
		"color spelling":  {history(message(7, worker, channel, human, "Which color do you prefer?")), "msg_7"},
		"before task":     {history(message(4, worker, channel, human, "What is your favourite colour?")), ""},
		"wrong recipient": {history(message(6, worker, channel, other, "What is your favourite colour?")), ""},
		"wrong channel":   {history(message(6, worker, "chn_other", human, "What is your favourite colour?")), ""},
		"other sender":    {history(message(6, other, channel, human, "What is your favourite colour?")), ""},
		"status line":     {history(message(6, worker, channel, human, "READY")), ""},
		"skips noise":     {history(message(3, worker, channel, human, "READY"), message(8, worker, channel, human, "Tell me your colour, please.")), "msg_8"},
		"malformed":       {[]byte("not json"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, found := liveQuestionAfter(test.history, worker, human, channel, task)
			if found != (test.want != "") || got.ID != test.want {
				t.Fatalf("liveQuestionAfter = %q found=%t, want %q", got.ID, found, test.want)
			}
		})
	}
}
