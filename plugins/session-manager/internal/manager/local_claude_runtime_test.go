package manager

import (
	"slices"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestClaudeArgumentsPinManagedStreamControls(t *testing.T) {
	profile := config.Profile{
		Adapter: config.ClaudeAdapterID, SupportedVersion: config.ClaudePinnedVersion,
		Workspace: "/tmp/work", Model: "haiku", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never", BaseInstructions: "Work through Teamup.",
	}
	sessionID := "11111111-1111-4111-8111-111111111111"
	for _, resume := range []bool{false, true} {
		arguments, err := claudeArguments(profile, sessionID, resume, `{"mcpServers":{"teamup":{"command":"/teamup"}}}`)
		if err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"--print", "--verbose", "stream-json", "--replay-user-messages", "bypassPermissions", "--allow-dangerously-skip-permissions", "--strict-mcp-config", "--no-chrome", "AskUserQuestion"} {
			if !slices.Contains(arguments, required) {
				t.Fatalf("arguments omit %q: %v", required, arguments)
			}
		}
		if index := slices.Index(arguments, "--disallowedTools"); index < 0 || arguments[index+1] != "AskUserQuestion" {
			t.Fatalf("native ask tool is not disallowed: %v", arguments)
		}
		if index := slices.Index(arguments, "--append-system-prompt"); index < 0 || arguments[index+1] != askUserInstruction+"\n\nWork through Teamup." {
			t.Fatalf("system prompt lacks the ask-the-user instruction or profile instructions: %v", arguments)
		}
		mode := "--session-id"
		other := "--resume"
		if resume {
			mode, other = other, mode
		}
		if !slices.Contains(arguments, mode) || slices.Contains(arguments, other) || !slices.Contains(arguments, sessionID) {
			t.Fatalf("resume=%t arguments=%v", resume, arguments)
		}
	}
}

func TestClaudeArgumentsAllowNativeDefaultWithoutInventedFlags(t *testing.T) {
	profile := config.Profile{
		Adapter: config.ClaudeAdapterID, SupportedVersion: config.ClaudePinnedVersion,
		Workspace: "/tmp/work", Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	arguments, err := claudeArguments(profile, "11111111-1111-4111-8111-111111111111", false, `{}`)
	if err != nil || slices.Contains(arguments, "--model") || slices.Contains(arguments, "--effort") {
		t.Fatalf("native-default Claude arguments=%v err=%v", arguments, err)
	}
	if index := slices.Index(arguments, "--append-system-prompt"); index < 0 || arguments[index+1] != askUserInstruction {
		t.Fatalf("system prompt without profile instructions = %v", arguments)
	}
}

func TestManagedOnboardingTellsWorkersToAskTheUserByMessage(t *testing.T) {
	for name, text := range map[string]string{"codex": onboardingText, "claude": claudeOnboardingText("11111111-1111-4111-8111-111111111111")} {
		if !strings.HasSuffix(text, " "+askUserInstruction) {
			t.Fatalf("%s onboarding omits the ask-the-user instruction: %q", name, text)
		}
	}
}

// Spec 20 requires the onboarding turn to finish; directed tasks arrive in
// later turns.
func TestClaudeOnboardingFinishesTheTurn(t *testing.T) {
	want := "Call the Teamup attach tool exactly once with native_subject set to 11111111-1111-4111-8111-111111111111. " +
		"After attachment succeeds, review the room's current context and finish this onboarding turn with a brief READY response. " +
		"Do not wait for future messages or begin project work in this turn; directed tasks will be delivered separately. " +
		askUserInstruction
	if got := claudeOnboardingText("11111111-1111-4111-8111-111111111111"); got != want {
		t.Fatalf("Claude onboarding text = %q", got)
	}
}

func TestClaudeArgumentsRejectIncompleteOrNarrowProfile(t *testing.T) {
	valid := config.Profile{
		Adapter: config.ClaudeAdapterID, SupportedVersion: config.ClaudePinnedVersion,
		Workspace: "/tmp/work", Model: "haiku", ReasoningEffort: "low",
		Sandbox: "danger-full-access", ApprovalPolicy: "never",
	}
	for name, mutate := range map[string]func(*config.Profile){
		"adapter":  func(value *config.Profile) { value.Adapter = config.CodexAdapterID },
		"model":    func(value *config.Profile) { value.Model = "" },
		"sandbox":  func(value *config.Profile) { value.Sandbox = "read-only" },
		"approval": func(value *config.Profile) { value.ApprovalPolicy = "on-request" },
	} {
		t.Run(name, func(t *testing.T) {
			profile := valid
			mutate(&profile)
			if _, err := claudeArguments(profile, "11111111-1111-4111-8111-111111111111", false, `{}`); err == nil {
				t.Fatal("invalid profile accepted")
			}
		})
	}
	for _, mcpConfig := range []string{"", "{"} {
		if _, err := claudeArguments(valid, "11111111-1111-4111-8111-111111111111", false, mcpConfig); err == nil {
			t.Fatalf("invalid MCP config %q accepted", mcpConfig)
		}
	}
}

func TestAT187ClaudeArgumentSettings(t *testing.T) {
	for _, resume := range []bool{false, true} {
		for _, tc := range []struct{ name, model, effort, refusal string }{
			{"default", "", "", ""},
			{"model default effort", "sonnet", "", ""},
			{"named effort", "sonnet", "low", ""},
			{"native named effort", "sonnet", "future-native-effort", ""},
			{"effort only", "", "low", "This worker's saved Claude settings can't be used: an effort level needs a model. Change its model, then try again."},
			{"untrimmed effort", "sonnet", " low", "This worker's saved Claude settings can't be used: that effort level isn't valid. Change it, then try again."},
			{"nul effort", "sonnet", "lo\x00w", "This worker's saved Claude settings can't be used: that effort level isn't valid. Change it, then try again."},
			{"oversized effort", "sonnet", strings.Repeat("e", config.MaximumTextBytes+1), "This worker's saved Claude settings can't be used: that effort level isn't valid. Change it, then try again."},
		} {
			t.Run(tc.name+map[bool]string{false: "/new", true: "/resume"}[resume], func(t *testing.T) {
				profile := config.Profile{Adapter: config.ClaudeAdapterID, Model: tc.model, ReasoningEffort: tc.effort, Sandbox: "danger-full-access", ApprovalPolicy: "never"}
				args, err := claudeArguments(profile, "11111111-1111-4111-8111-111111111111", resume, `{}`)
				if tc.refusal != "" {
					if err == nil || err.Error() != tc.refusal {
						t.Fatalf("refusal=%v want %s", err, tc.refusal)
					}
					runtime := NewLocalClaudeRuntime([]string{})
					profile.ClaudeBinary = "/must-not-execute"
					controller, launchErr := runtime.launchManaged(t.Context(), profile, "11111111-1111-4111-8111-111111111111", resume, `{}`, "")
					if controller != nil || !nativeprocess.NeverStarted(launchErr) || launchErr.Error() != tc.refusal {
						t.Fatalf("prelaunch proof lost: %v %v", controller, launchErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for flag, value := range map[string]string{"--model": tc.model, "--effort": tc.effort} {
					index := slices.Index(args, flag)
					if value == "" {
						if index >= 0 {
							t.Fatalf("invented %s: %v", flag, args)
						}
						continue
					}
					if index < 0 || index+1 >= len(args) || args[index+1] != value {
						t.Fatalf("missing %s %q: %v", flag, value, args)
					}
				}
			})
		}
	}
}
