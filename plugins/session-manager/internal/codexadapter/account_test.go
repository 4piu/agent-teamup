package codexadapter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func TestCapabilitiesReadsAccountBeforeModels(t *testing.T) {
	for _, tc := range []struct {
		name, account string
		signedOut     bool
	}{
		{"signed out", `{"account":null,"requiresOpenaiAuth":true}`, true},
		{"no account field", `{"requiresOpenaiAuth":true}`, true},
		{"ChatGPT", `{"account":{"type":"chatgpt","planType":"plus"},"requiresOpenaiAuth":true}`, false},
		{"external key", `{"account":null,"requiresOpenaiAuth":false}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := t.TempDir()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			a := &Adapter{Project: folder, Launch: func(ctx context.Context, opt codex.LaunchOptions) (Native, error) {
				opt.Executable = executable
				opt.Args = []string{"-test.run=^TestAccountProbeAppServer$"}
				opt.Environment = append(opt.Environment, "TEAMUP_TEST_CODEX_ACCOUNT="+tc.account)
				return codex.Launch(ctx, opt)
			}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			caps, err := a.Capabilities(ctx)
			if tc.signedOut {
				if !errors.Is(err, adapter.ErrSignedOut) {
					t.Errorf("got %v, want ErrSignedOut", err)
				}
			} else if err != nil || !reflect.DeepEqual(caps.Models, []adapter.ModelChoice{{Model: "fixture", Efforts: []string{"low"}}}) {
				t.Errorf("unexpected models: %+v, %v", caps.Models, err)
			}
			trace, err := os.ReadFile(filepath.Join(folder, "requests"))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"account/read"}
			if !tc.signedOut {
				want = append(want, "model/list", "thread/list")
			}
			if got := strings.Fields(string(trace)); !reflect.DeepEqual(got, want) {
				t.Fatalf("requests = %v, want %v", got, want)
			}
		})
	}
}

func TestAccountProbeAppServer(t *testing.T) {
	account := os.Getenv("TEAMUP_TEST_CODEX_ACCOUNT")
	if account == "" {
		return
	}
	trace, err := os.Create("requests")
	if err != nil {
		t.Fatal(err)
	}
	defer trace.Close()
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var request struct {
			ID     json.RawMessage
			Method string
			Params json.RawMessage
		}
		if decoder.Decode(&request) != nil {
			return
		}
		if request.ID == nil {
			continue
		}
		var result any
		switch request.Method {
		case "initialize":
			platform := runtime.GOOS
			if platform == "darwin" {
				platform = "macos"
			}
			dir, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			result = map[string]string{"userAgent": "fixture", "platformOs": platform, "platformFamily": "unix", "codexHome": dir}
		case "account/read":
			if !bytes.Equal(request.Params, []byte(`{"refreshToken":false}`)) {
				t.Fatalf("unexpected account parameters: %s", request.Params)
			}
			result = json.RawMessage(account)
		case "model/list":
			result = json.RawMessage(`{"data":[{"id":"fixture","model":"fixture","displayName":"Fixture","defaultReasoningEffort":"low","supportedReasoningEfforts":[{"reasoningEffort":"low"}]}]}`)
		case "thread/list":
			result = json.RawMessage(`{"data":[]}`)
		default:
			t.Fatalf("unexpected method %s", request.Method)
		}
		if request.Method != "initialize" {
			if _, err := trace.WriteString(request.Method + "\n"); err != nil {
				t.Fatal(err)
			}
		}
		if err := encoder.Encode(map[string]any{"id": request.ID, "result": result}); err != nil {
			t.Fatal(err)
		}
	}
}
