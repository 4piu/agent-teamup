package manager

import (
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
)

func TestACPManagedOnboardingHasNoDefaultTaskDeadline(t *testing.T) {
	for _, harness := range []string{"copilot", "cursor", config.GrokAdapterID, config.KimiAdapterID, config.QwenAdapterID} {
		for _, operation := range []string{"spawn-and-acquire", "enroll"} {
			t.Run(harness+"/"+operation, func(t *testing.T) {
				var manager *NativeManager
				profileID, harnessID, sessionID := harness, harness, copilotFixtureSession
				var observations func() ([]bool, []string)
				switch harness {
				case "copilot":
					var runtime *fakeCopilotRuntime
					manager, _, runtime = copilotManagerFixture(t)
					observations = func() ([]bool, []string) {
						var deadlines []bool
						var texts []string
						for _, c := range runtime.controllers {
							deadlines = append(deadlines, c.promptDeadlines...)
							texts = append(texts, c.promptTexts...)
						}
						return deadlines, texts
					}
				case "cursor":
					var runtime *fakeCursorRuntime
					manager, _, runtime = cursorManagerFixture(t)
					sessionID = cursorFixtureSession
					observations = func() ([]bool, []string) {
						var deadlines []bool
						var texts []string
						for _, c := range runtime.controllers {
							deadlines = append(deadlines, c.promptDeadlines...)
							texts = append(texts, c.promptTexts...)
						}
						return deadlines, texts
					}
				default:
					var runtime *fakeCandidateACPRuntime
					manager, _, runtime = candidateACPManagerFixture(t, harness, true)
					harnessID, profileID = "candidate", "candidate"
					observations = func() ([]bool, []string) {
						var deadlines []bool
						var texts []string
						for _, c := range runtime.controllers {
							deadlines = append(deadlines, c.promptDeadlines...)
							texts = append(texts, c.promptTexts...)
						}
						return deadlines, texts
					}
				}
				ctx := context.Background()
				wantPrompts := 1
				if operation == "enroll" {
					successfulProjection(t, manager.Enroll(ctx, EnrollRequest{
						CommandID: testCommand, InputDigest: testDigest(harness + operation),
						Input: operations.EnrollInput{HarnessID: harnessID, ProfileID: profileID, NativeConversationID: sessionID},
					}))
				} else {
					spawned := successfulProjection(t, manager.Spawn(ctx, SpawnRequest{
						CommandID: testCommand, InputDigest: testDigest(harness + operation),
						Input: operations.SpawnInput{HarnessID: harnessID, ProfileID: profileID},
					}))
					released := successfulProjection(t, manager.Mutate(ctx, MutationRequest{
						CommandID: "cmd_no_task_deadline_release", InputDigest: testDigest("release"), Operation: "controller.release",
						Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: spawned.Revision},
					}))
					successfulProjection(t, manager.Mutate(ctx, MutationRequest{
						CommandID: "cmd_no_task_deadline_acquire", InputDigest: testDigest("acquire"), Operation: "controller.acquire",
						Input: operations.MutationInput{BindingID: spawned.BindingID, ExpectedRevision: released.Revision},
					}))
					wantPrompts = 2
				}
				deadlines, texts := observations()
				if len(deadlines) != wantPrompts || len(texts) != wantPrompts {
					t.Fatalf("onboarding observations deadlines=%v texts=%v", deadlines, texts)
				}
				for i, deadline := range deadlines {
					if deadline || !strings.Contains(texts[i], "finish this onboarding turn") || strings.Contains(texts[i], "wait for a directed task") {
						t.Fatalf("onboarding %d inherited a task deadline or waits for future work: deadline=%t text=%q", i, deadline, texts[i])
					}
					if harness == "copilot" && !strings.Contains(texts[i], askUserInstruction) {
						t.Fatalf("Copilot onboarding %d omits the ask-the-user instruction: %q", i, texts[i])
					}
				}
			})
		}
	}
}
