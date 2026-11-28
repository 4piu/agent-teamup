//go:build linux

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"
)

func liveTaskController(t *testing.T) (*Controller, string, Capabilities) {
	t.Helper()
	if os.Getenv("TEAMUP_RUN_COPILOT_TASK_LIVE") != "1" || testing.Short() {
		t.Skip("set TEAMUP_RUN_COPILOT_TASK_LIVE=1 for disposable Copilot task verification")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := exec.LookPath("copilot")
	if err != nil {
		binary = filepath.Join(home, ".bun", "bin", "copilot")
	}
	root, err := os.MkdirTemp("", "teamup-copilot-task-live.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("retained private test evidence at %s after failed test or unverified cleanup", root)
			return
		}
		if removeErr := os.RemoveAll(root); removeErr != nil {
			t.Errorf("remove isolated test evidence: %v", removeErr)
		}
	})
	workspace := filepath.Join(root, "workspace")
	isolatedHome := filepath.Join(root, "copilot-home")
	for _, directory := range []string{workspace, isolatedHome} {
		if err = os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configuration, err := os.ReadFile(filepath.Join(home, ".copilot", "config.json"))
	if err != nil {
		t.Fatal("Copilot authentication configuration is unavailable")
	}
	if err = os.WriteFile(filepath.Join(isolatedHome, "config.json"), configuration, 0o600); err != nil {
		t.Fatal(err)
	}
	environment := append(os.Environ(), "COPILOT_HOME="+isolatedHome, "PWD="+workspace)
	arguments := []string{"--acp", "--allow-all", "--disable-builtin-mcps", "--no-experimental", "--no-custom-instructions", "--no-auto-update", "--no-color", "--no-remote-export", "-C", workspace}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	controller, err := Launch(ctx, LaunchOptions{Executable: binary, Args: arguments, Directory: workspace, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := nativeprocess.LocalObserver().Capture(controller.ProcessID())
	if err != nil {
		_ = controller.Close(context.Background())
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer closeCancel()
		if closeErr := controller.Close(closeCtx); closeErr != nil {
			t.Errorf("close test-owned Copilot: %v", closeErr)
		}
		absent, proofErr := nativeprocess.LocalObserver().Absent(identity)
		if proofErr != nil || !absent {
			t.Errorf("test-owned controller group absence: absent=%v err=%v", absent, proofErr)
		} else {
			t.Logf("cleanup: controller/group %d absent; isolated conversation store removed by test cleanup", identity.PID)
		}
	})
	capabilities, err := controller.Initialize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return controller, workspace, capabilities
}

func TestLiveCopilotTaskModelPreflight(t *testing.T) {
	controller, workspace, capabilities := liveTaskController(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := controller.NewSession(ctx, workspace, liveTaskMCPServers(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("preflight session=%s close_session=%v (no Prompt submitted)", session.ID, capabilities.CloseSession)
	models, err := json.Marshal(session.Models)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("advertised models: %s; config option count=%d", models, len(session.ConfigOptions))
	for _, option := range session.ConfigOptions {
		encoded, encodeErr := json.Marshal(option)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		t.Logf("config option: %s", encoded)
	}
	liveTaskCheckModel(t, session)
	if capabilities.CloseSession {
		if err = controller.CloseSession(ctx, session.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// liveTaskCheckModel logs the session's own model and fails when Copilot's
// current model is not one of the models it lists for the session.
func liveTaskCheckModel(t *testing.T, session Session) {
	t.Helper()
	current, _ := session.Models["currentModelId"].(string)
	list, _ := session.Models["availableModels"].([]any)
	for _, entry := range list {
		if m, ok := entry.(map[string]any); ok && m["modelId"] == current && current != "" {
			t.Logf("session model=%s (the session's currentModelId)", current)
			return
		}
	}
	t.Fatalf("session currentModelId %q is not among availableModels %v", current, session.Models["availableModels"])
}

func liveTaskMCPServers(t *testing.T) []MCPServer {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "disposable-lifecycle-test", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "status", Description: "Return the disposable test server's status."}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return nil, map[string]string{"status": "ready"}, nil
	})
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	httpServer := httptest.NewServer(transport)
	t.Cleanup(httpServer.Close)
	return []MCPServer{{Type: "http", Name: "lifecycle-test", URL: httpServer.URL, Headers: []HTTPHeader{{Name: "X-Test-Instance", Value: "disposable"}}}}
}

func TestLiveCopilotTaskLifecycle(t *testing.T) {
	if os.Getenv("TEAMUP_RUN_COPILOT_TASK_LIVE") != "1" || testing.Short() {
		t.Skip("set TEAMUP_RUN_COPILOT_TASK_LIVE=1 for disposable Copilot task verification")
	}
	t.Run("completion_and_caller_departure", func(t *testing.T) {
		controller, workspace, session := liveTaskSession(t)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result, err := controller.Prompt(ctx, session.ID, "Reply with exactly READY. Do not call tools or delegate work.")
		if err != nil || result.SessionID != session.ID || result.StopReason != "end_turn" {
			t.Fatalf("baseline terminal: result=%+v err=%v", result, err)
		}
		t.Logf("baseline session=%s terminal=%s", session.ID, result.StopReason)
		task, err := controller.StartPrompt(ctx, session.ID, liveTaskShellPrompt("wait", 5), PromptOptions{})
		if err != nil {
			t.Fatal(err)
		}
		child := liveTaskAwaitShell(t, ctx, controller, task, workspace, "wait")
		waitCtx, endWait := context.WithCancel(ctx)
		endWait()
		if _, err = task.Wait(waitCtx); !errors.Is(err, context.Canceled) {
			t.Fatalf("departed caller Wait: %v", err)
		}
		controller.mu.Lock()
		retained := controller.tasks[session.ID] == task && controller.pending[task.id] != nil
		controller.mu.Unlock()
		if controller.Idle() || !retained || !child.alive(t) {
			t.Fatalf("caller departure lost busy task: idle=%v retained=%v", controller.Idle(), retained)
		}
		t.Log("caller departure: native child alive, busy task and original response association retained")
		result, err = task.Wait(ctx)
		if err != nil || result.SessionID != session.ID || result.StopReason != "end_turn" {
			t.Fatalf("retained exact terminal: result=%+v err=%v", result, err)
		}
		if _, err = os.Stat(filepath.Join(workspace, "wait.finished")); err != nil {
			t.Fatal("native shell did not complete its marker")
		}
		t.Logf("retained task terminal=%s; native completion marker present", result.StopReason)
	})
	for _, mode := range []string{"explicit", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			controller, workspace, session := liveTaskSession(t)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			options := PromptOptions{}
			if mode == "deadline" {
				options.Timeout = 30 * time.Second
			}
			started := time.Now()
			task, err := controller.StartPrompt(ctx, session.ID, liveTaskShellPrompt(mode, 60), options)
			if err != nil {
				t.Fatal(err)
			}
			child := liveTaskAwaitShell(t, ctx, controller, task, workspace, mode)
			t.Logf("native task started after %s; session=%s child=%d", time.Since(started).Round(time.Millisecond), session.ID, child.pid)
			var result PromptResult
			if mode == "explicit" {
				started = time.Now()
				result, err = task.Cancel(ctx)
			} else {
				result, err = task.Wait(ctx)
			}
			controller.mu.Lock()
			intent := task.cancellationReason
			controller.mu.Unlock()
			t.Logf("%s outcome after %s: terminal=%s cancellation_reason=%s intent=%s err=%v", mode, time.Since(started).Round(time.Millisecond), result.StopReason, result.CancellationReason, intent, err)
			if intent != mode {
				t.Fatalf("cancellation intent=%q, want %q", intent, mode)
			}
			if err != nil {
				select {
				case <-controller.Done():
					t.Log("unconfirmed native result: owned controller exited; no cancelled/success claim")
				default:
					t.Fatalf("task error without stopped controller: %v", err)
				}
				return
			}
			if result.SessionID != session.ID || result.StopReason == "" {
				t.Fatalf("missing exact terminal: %+v", result)
			}
			if result.StopReason == "cancelled" && result.CancellationReason != mode || result.StopReason != "cancelled" && result.CancellationReason != "" {
				t.Fatalf("misclassified terminal: %+v", result)
			}
			liveTaskObserveChildStop(t, child)
			next, nextErr := controller.Prompt(ctx, session.ID, "Reply with exactly NEXT. Do not call tools or delegate work.")
			if nextErr != nil || next.SessionID != session.ID || next.StopReason != "end_turn" {
				t.Fatalf("same-session next turn: result=%+v err=%v", next, nextErr)
			}
			t.Logf("same-session successor terminal=%s; native ID unchanged", next.StopReason)
		})
	}
}

func liveTaskSession(t *testing.T) (*Controller, string, Session) {
	t.Helper()
	controller, workspace, capabilities := liveTaskController(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := controller.NewSession(ctx, workspace, liveTaskMCPServers(t))
	if err != nil {
		t.Fatal(err)
	}
	liveTaskCheckModel(t, session)
	t.Cleanup(func() {
		select {
		case <-controller.Done():
			return
		default:
		}
		if capabilities.CloseSession {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer closeCancel()
			if closeErr := controller.CloseSession(closeCtx, session.ID); closeErr != nil {
				t.Errorf("close disposable session: %v", closeErr)
			}
		}
	})
	return controller, workspace, session
}

func liveTaskShellPrompt(prefix string, seconds int) string {
	command := fmt.Sprintf("sleep %d & child=$!; printf '%%s\\n' \"$child\" > %s.pid; printf started > %s.started; wait \"$child\"; printf finished > %s.finished", seconds, prefix, prefix, prefix)
	return "For this disposable verification, use your shell tool to run exactly this command in the current working directory: `" + command + "`. Wait for that command to finish (including any tool continuation), then reply DONE. Do not delegate, inspect other files, or use any other tool."
}

type liveTaskChild struct {
	pid   int
	ticks string
	pidfd int
}

func liveTaskCaptureChild(pid int) (liveTaskChild, error) {
	ticks, _, err := liveTaskChildState(pid)
	if err != nil {
		return liveTaskChild{}, err
	}
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return liveTaskChild{}, err
	}
	currentTicks, _, err := liveTaskChildState(pid)
	if err != nil || currentTicks != ticks {
		_ = unix.Close(pidfd)
		return liveTaskChild{}, errors.New("child identity changed while pinning cleanup handle")
	}
	return liveTaskChild{pid: pid, ticks: ticks, pidfd: pidfd}, nil
}

func liveTaskChildState(pid int) (string, string, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", "", err
	}
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return "", "", errors.New("malformed child process identity")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) <= 19 {
		return "", "", errors.New("incomplete child process identity")
	}
	return fields[19], fields[0], nil
}

func (child liveTaskChild) alive(t *testing.T) bool {
	t.Helper()
	ticks, state, err := liveTaskChildState(child.pid)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return ticks == child.ticks && state != "Z" && state != "X"
}

func liveTaskAwaitShell(t *testing.T, ctx context.Context, controller *Controller, task *PromptTask, workspace, prefix string) liveTaskChild {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(workspace, prefix+".started")); err == nil {
			data, readErr := os.ReadFile(filepath.Join(workspace, prefix+".pid"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if parseErr != nil || pid <= 0 {
				t.Fatal("invalid native-written child PID")
			}
			child, captureErr := liveTaskCaptureChild(pid)
			if captureErr != nil {
				t.Fatal(captureErr)
			}
			t.Cleanup(func() {
				defer unix.Close(child.pidfd)
				if child.alive(t) {
					t.Logf("cleanup: terminating still-running exact test-owned shell child %d", child.pid)
					if killErr := unix.PidfdSendSignal(child.pidfd, syscall.SIGKILL, nil, 0); killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
						t.Error(killErr)
					}
					liveTaskObserveChildStop(t, child)
					if child.alive(t) {
						t.Errorf("cleanup could not prove exact test-owned child %d stopped", child.pid)
					}
				}
			})
			if controller.Idle() || !child.alive(t) {
				t.Fatal("native start marker did not establish a busy live task")
			}
			return child
		}
		select {
		case <-task.done:
			result, err := task.outcome()
			t.Fatalf("native start not established; terminal=%+v err=%v", result, err)
		case <-ctx.Done():
			t.Fatal("native start not established before observation budget")
		case <-ticker.C:
		}
	}
}

func TestLiveTaskChildCleanupHandle(t *testing.T) {
	command := exec.Command("sleep", "60")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	child, err := liveTaskCaptureChild(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(child.pidfd)
	if !child.alive(t) {
		t.Fatal("new owned child not live")
	}
	if err = unix.PidfdSendSignal(child.pidfd, syscall.SIGKILL, nil, 0); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	if child.alive(t) {
		t.Fatal("pinned cleanup handle did not stop exact child")
	}
}

func liveTaskObserveChildStop(t *testing.T, child liveTaskChild) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for child.alive(t) && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if child.alive(t) {
		t.Logf("native tool limitation: exact shell child %d still running after terminal response", child.pid)
	} else {
		t.Logf("exact shell child %d stopped", child.pid)
	}
}
