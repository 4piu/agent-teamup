package copilotadapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestClassify(t *testing.T) {
	a := &Adapter{}
	for _, tc := range []struct {
		code    int64
		message string
		kind    acp.ErrorKind
		want    adapter.Class
	}{
		{-32002, "Resource not found: Session missing", acp.ErrorRemote, adapter.ConversationUnavailable},
		{-32000, "Authentication required", acp.ErrorRemote, adapter.AuthRequired},
		{-32002, "Authentication required", acp.ErrorRemote, adapter.Recoverable},
		{-32000, "Authentication required", acp.ErrorProtocol, adapter.Recoverable},
		{-32000, "Authentication required extra", acp.ErrorRemote, adapter.Recoverable},
	} {
		t.Run(fmt.Sprint(tc.code, tc.message, tc.kind), func(t *testing.T) {
			err := fmt.Errorf("wrapped: %w", &acp.ControllerError{Kind: tc.kind, Code: tc.code, Message: tc.message})
			if got := a.Classify(err); got != tc.want {
				t.Fatalf("class=%v want %v", got, tc.want)
			}
		})
	}
	if a.Classify(errors.New("quota")) != adapter.Recoverable {
		t.Fatal("unrecorded error classified")
	}
}
func TestStaticAndStopped(t *testing.T) {
	a := &Adapter{}
	c := a.Static()
	if !c.AbortTurn || c.Compact || c.ChangeModel || c.Autocompact != nil || !reflect.DeepEqual(c.RemoveOptions, []string{"keep", "delete"}) {
		t.Fatalf("static=%+v", c)
	}
}
func TestStoppedOperations(t *testing.T) {
	a := &Adapter{}
	for _, err := range []error{a.Land(context.Background(), "request", "mail"), a.AbortTurn(context.Background(), adapter.Subject{})} {
		if err == nil || err.Error() != "Copilot is not running." {
			t.Fatalf("stopped error=%v", err)
		}
	}
}

type catalogNative struct {
	Native
	pages []acp.SessionPage
	calls int
}

func (n *catalogNative) ListSessionPage(context.Context, string, *string) (acp.SessionPage, error) {
	i := n.calls
	n.calls++
	if i >= len(n.pages) {
		return acp.SessionPage{}, errors.New("unexpected extra page")
	}
	return n.pages[i], nil
}
func TestCandidatesStops(t *testing.T) {
	cursor := "next"
	for _, tc := range []struct {
		name        string
		pages       []acp.SessionPage
		want, calls int
	}{
		{"last page", []acp.SessionPage{{Sessions: []acp.SessionInfo{{ID: "a", CWD: "/p", Title: "first"}}}}, 1, 1},
		{"repeat", []acp.SessionPage{{Sessions: []acp.SessionInfo{{ID: "a", CWD: "/p"}}, NextCursor: &cursor}, {Sessions: []acp.SessionInfo{{ID: "a", CWD: "/p"}}, NextCursor: &cursor}}, 1, 2},
		{"empty last", []acp.SessionPage{{NextCursor: &cursor}, {}}, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &catalogNative{pages: tc.pages}
			got, err := (&Adapter{Project: "/p"}).candidates(context.Background(), n)
			if err != nil || len(got) != tc.want || n.calls != tc.calls {
				t.Fatalf("got=%v calls=%d err=%v", got, n.calls, err)
			}
		})
	}
	rows := make([]acp.SessionInfo, 205)
	for i := range rows {
		rows[i] = acp.SessionInfo{ID: fmt.Sprint(i), CWD: "/p"}
	}
	n := &catalogNative{pages: []acp.SessionPage{{Sessions: rows, NextCursor: &cursor}}}
	got, err := (&Adapter{Project: "/p"}).candidates(context.Background(), n)
	if err != nil || len(got) != 200 || n.calls != 1 {
		t.Fatalf("bound len=%d calls=%d err=%v", len(got), n.calls, err)
	}
}

const ownedID = "12345678-1234-1234-1234-123456789abc"

func TestACPHelper(t *testing.T) {
	if os.Getenv("COPILOT_ADAPTER_FIXTURE_HELPER") != "1" {
		return
	}
	reader := bufio.NewScanner(os.Stdin)
	writer := json.NewEncoder(os.Stdout)
	var pending json.RawMessage
	for reader.Scan() {
		var r struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(reader.Bytes(), &r) != nil {
			os.Exit(3)
		}
		if path := os.Getenv("COPILOT_ADAPTER_FIXTURE_LOG"); path != "" {
			f, _ := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			f.Write(append(append([]byte{}, reader.Bytes()...), '\n'))
			f.Close()
		}
		reply := func(id json.RawMessage, result any) {
			_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		}
		switch r.Method {
		case "initialize":
			reply(r.ID, map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": "copilot", "version": "future-unpinned"}})
		case "session/new":
			res := map[string]any{"sessionId": ownedID}
			switch v := os.Getenv("COPILOT_ADAPTER_FIXTURE_MODELS"); v {
			case "none":
			case "null":
				res["models"] = nil
			case "empty":
				res["models"] = map[string]any{"availableModels": []any{}, "currentModelId": "auto"}
			default:
				ids := []string{"auto", "auto"}
				if v != "" {
					ids = strings.Split(v, ",")
				}
				list := []any{}
				for _, id := range ids {
					list = append(list, map[string]any{"modelId": id, "name": id})
				}
				res["models"] = map[string]any{"availableModels": list, "currentModelId": ids[0]}
			}
			reply(r.ID, res)
		case "session/load":
			var p struct {
				Servers []acp.MCPServer `json:"mcpServers"`
			}
			_ = json.Unmarshal(r.Params, &p)
			if len(p.Servers) != 1 || p.Servers[0].Type != "http" || p.Servers[0].Name != "teamup" || len(p.Servers[0].Headers) != 1 || !strings.HasPrefix(p.Servers[0].Headers[0].Value, "Bearer ") {
				os.Exit(4)
			}
			reply(r.ID, map[string]any{})
		case "session/list":
			reply(r.ID, map[string]any{"sessions": []any{}})
		case "session/prompt":
			if to := os.Getenv("COPILOT_ADAPTER_FIXTURE_APPEND_TO"); to != "" {
				if from := os.Getenv("COPILOT_ADAPTER_FIXTURE_APPEND_DATA"); from != "" {
					f, _ := os.OpenFile(to, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
					f.WriteString(from)
					f.Close()
				}
				if os.Getenv("COPILOT_ADAPTER_FIXTURE_TRUNCATE") == "1" {
					_ = os.Truncate(to, 1)
				}
				if os.Getenv("COPILOT_ADAPTER_FIXTURE_UNREADABLE") == "1" {
					if err := os.Rename(to, to+".original"); err != nil {
						os.Exit(5)
					}
					if err := os.Mkdir(to, 0700); err != nil {
						os.Exit(6)
					}
				}
			}
			if os.Getenv("COPILOT_ADAPTER_FIXTURE_UPDATE") == "1" {
				_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": ownedID, "update": map[string]any{"sessionUpdate": "usage_update"}}})
			}
			if text := os.Getenv("COPILOT_ADAPTER_FIXTURE_REPLY"); text != "" {
				_ = writer.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
					"sessionId": ownedID, "update": map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]string{"type": "text", "text": text}},
				}})
			}
			if os.Getenv("COPILOT_ADAPTER_FIXTURE_HOLD") == "1" {
				pending = r.ID
			} else {
				stop := os.Getenv("COPILOT_ADAPTER_FIXTURE_STOP")
				if stop == "" {
					stop = "end_turn"
				}
				reply(r.ID, map[string]string{"stopReason": stop})
			}
		case "session/cancel":
			if pending != nil {
				reply(pending, map[string]string{"stopReason": "cancelled"})
				pending = nil
			}
		default:
			if len(r.ID) > 0 {
				reply(r.ID, map[string]any{})
			}
		}
	}
	os.Exit(0)
}
func helperLauncher(t *testing.T, hold bool, log string) Launcher {
	t.Helper()
	return func(ctx context.Context, o acp.LaunchOptions) (Native, error) {
		base := []string{"--acp", "--allow-all", "--no-custom-instructions", "--no-auto-update", "--no-color"}
		if !reflect.DeepEqual(o.Args, base) && !reflect.DeepEqual(o.Args, append(append([]string{}, base...), "--disable-mcp-server", "teamup")) {
			t.Errorf("launch args=%v", o.Args)
		}
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		env := append(os.Environ(), "COPILOT_ADAPTER_FIXTURE_HELPER=1", "COPILOT_ADAPTER_FIXTURE_LOG="+log)
		if hold {
			env = append(env, "COPILOT_ADAPTER_FIXTURE_HOLD=1")
		}
		return acp.Launch(ctx, acp.LaunchOptions{Executable: exe, Args: []string{"-test.run=^TestACPHelper$"}, Directory: o.Directory, Environment: env, CloseGrace: 2 * time.Second})
	}
}
func takeEvent(t *testing.T, events <-chan adapter.Event, want adapter.EventKind) {
	t.Helper()
	select {
	case e := <-events:
		if e.Kind != want {
			t.Fatalf("event=%+v want=%v", e, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("missing event %v", want)
	}
}
func TestPromptLifecycle(t *testing.T) {
	project := copilotToolsProject(t)
	log := filepath.Join(project, "acp.jsonl")
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, true, log)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	subject := adapter.Subject{Namespace: "copilot", Value: ownedID}
	events, err := a.Start(ctx, adapter.Launch{Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	takeEvent(t, events, adapter.Idle)
	if err = a.AbortTurn(ctx, subject); err == nil || err.Error() != "The worker has no task running." {
		t.Fatalf("no task error=%v", err)
	}
	if err = a.Land(ctx, "r1", "first"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	if err = a.Land(ctx, "r2", "second"); err == nil || err.Error() != "Copilot is busy." {
		t.Fatalf("busy error=%v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		data, _ := os.ReadFile(log)
		if bytes.Contains(data, []byte(`"method":"session/prompt"`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("prompt not submitted")
		}
		time.Sleep(time.Millisecond)
	}
	if err = a.AbortTurn(ctx, subject); err != nil {
		t.Fatal(err)
	}
	// The cancelled result answers the turn, so it is taken.
	takeEvent(t, events, adapter.Taken)
	takeEvent(t, events, adapter.Idle)
	if err = a.Land(ctx, "r3", "third"); err != nil {
		t.Fatal(err)
	}
	takeEvent(t, events, adapter.Busy)
	// A process exit is observed independently of any prompt response.
	if err = a.native.Close(ctx); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	found := false
	for !found {
		select {
		case e := <-events:
			found = e.Kind == adapter.Exited
		case <-time.After(time.Until(deadline)):
			t.Fatal("exit not observed")
		}
	}
}
func TestCreateSetupAndCapabilityRead(t *testing.T) {
	project := t.TempDir()
	log := filepath.Join(project, "acp.jsonl")
	a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, false, log)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := a.Capabilities(ctx)
	if err != nil || c.DefaultModel == nil || *c.DefaultModel != "auto" {
		t.Fatalf("caps=%+v err=%v", c, err)
	}
	if !reflect.DeepEqual(c.RemoveOptions, []string{"keep", "delete"}) {
		t.Fatalf("reported remove options = %v, want keep and delete", c.RemoveOptions)
	}
	data, _ := os.ReadFile(log)
	if bytes.Contains(data, []byte("session/new")) {
		t.Fatal("capability read created a session")
	}
	subject, err := a.Create(ctx, project, nil, "auto", nil)
	if err != nil || subject.Value != ownedID {
		t.Fatalf("create=%+v err=%v", subject, err)
	}
	data, _ = os.ReadFile(log)
	if !bytes.Contains(data, []byte("Teamup created this conversation. Reply with OK.")) {
		t.Fatal("setup prompt missing")
	}
}

func countPrompts(log string) int {
	data, _ := os.ReadFile(log)
	return bytes.Count(data, []byte(`"method":"session/prompt"`))
}

// Create uses Copilot's own list when present and allows its default when omitted.
func TestCreateChecksCopilotModelList(t *testing.T) {
	const refused = "Copilot doesn't offer the model %s."
	for _, c := range []struct {
		name, models, model string
		effort              *string
		ok, unsupported     bool
	}{
		{name: "auto listed twice", model: "auto", ok: true},
		{name: "unlisted model", model: "gpt-5-mini"},
		{name: "auto with models omitted", models: "none", model: "auto", ok: true},
		{name: "non-auto with models omitted", models: "none", model: "gpt-5-mini"},
		{name: "present list without auto", models: "gpt-5-mini", model: "auto"},
		{name: "null models field", models: "null", model: "auto"},
		{name: "empty list", models: "empty", model: "auto"},
		{name: "listed non-auto", models: "auto,gpt-5-mini", model: "gpt-5-mini", ok: true},
		{name: "case sensitive", models: "auto", model: "Auto"},
		{name: "effort on listed model", model: "auto", effort: new(string), unsupported: true},
		{name: "unlisted model with effort reports the model", model: "gpt-5-mini", effort: new(string)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("COPILOT_ADAPTER_FIXTURE_MODELS", c.models)
			project := t.TempDir()
			log := filepath.Join(project, "acp.jsonl")
			a := &Adapter{Project: project, Executable: "/fake", Launch: helperLauncher(t, false, log)}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			subject, err := a.Create(ctx, project, nil, c.model, c.effort)
			switch {
			case c.ok:
				if err != nil || subject.Value != ownedID || countPrompts(log) != 1 {
					t.Fatalf("subject=%+v err=%v prompts=%d", subject, err, countPrompts(log))
				}
			case c.unsupported:
				if !errors.Is(err, adapter.ErrUnsupported) || countPrompts(log) != 0 {
					t.Fatalf("err=%v prompts=%d", err, countPrompts(log))
				}
			default:
				var ua *adapter.UserActionError
				if !errors.As(err, &ua) || ua.Text != fmt.Sprintf(refused, c.model) || countPrompts(log) != 0 {
					t.Fatalf("err=%v prompts=%d", err, countPrompts(log))
				}
			}
		})
	}
}

// The setup prompt of a created conversation runs without the teamup tools;
// a started conversation keeps them.
func TestCreateDisablesTheTeamupServerAndStartDoesNot(t *testing.T) {
	project := copilotToolsProject(t)
	create := helperLauncher(t, false, filepath.Join(project, "acp.jsonl"))
	start := helperLauncher(t, true, filepath.Join(project, "acp.jsonl"))
	var launches [][]string
	a := &Adapter{Project: project, Executable: "/fake", Launch: func(ctx context.Context, o acp.LaunchOptions) (Native, error) {
		launches = append(launches, append([]string{}, o.Args...))
		if len(launches) == 1 {
			return create(ctx, o)
		}
		return start(ctx, o)
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	subject, err := a.Create(ctx, project, nil, "auto", nil)
	if err != nil {
		t.Fatal(err)
	}
	var appProcess localruntime.ProcessIdentity
	events, err := a.Start(ctx, adapter.Launch{ReportProcess: func(identity localruntime.ProcessIdentity) { appProcess = identity }, Subject: subject, Folder: project})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	if appProcess.PID <= 0 || appProcess.PID == os.Getpid() || appProcess.Started == 0 {
		t.Fatalf("owned process = %+v", appProcess)
	}
	takeEvent(t, events, adapter.Idle)
	if len(launches) != 2 {
		t.Fatalf("launches = %v", launches)
	}
	has := func(args []string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--disable-mcp-server" && args[i+1] == "teamup" {
				return true
			}
		}
		return false
	}
	if !has(launches[0]) {
		t.Fatalf("Create launched without disabling the teamup server: %v", launches[0])
	}
	if has(launches[1]) {
		t.Fatalf("Start disabled the teamup server: %v", launches[1])
	}
}
