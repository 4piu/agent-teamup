package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func TestCodexSharedConnectorConformance(t *testing.T) {
	t.Run("bootstrap lifecycle", func(t *testing.T) {
		connectortest.RunBootstrapLifecycle(t, connectortest.BootstrapAdapter{
			Install: func(root, executable string) error {
				plan, err := PlanBootstrap(root, executable, codexFixtureProgram("/opt/codex/bin/codex"), "prj_00000000000000000000000000")
				if err != nil {
					return err
				}
				return ApplyBootstrap(plan)
			},
			Uninstall: func(root string) error {
				plan, err := PlanUnbootstrap(root)
				if err != nil {
					return err
				}
				return ApplyBootstrap(plan)
			},
			State: func(root string) (string, error) {
				var state strings.Builder
				for _, name := range []string{"config.toml", "hooks.json"} {
					data, err := os.ReadFile(filepath.Join(root, ".codex", name))
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					if err != nil {
						return "", err
					}
					if strings.Contains(string(data), "TEAMUP CODEX CONNECTOR") || strings.Contains(string(data), `"server": "teamup"`) {
						state.WriteString(name)
						state.WriteByte('\n')
						state.Write(data)
					}
				}
				return state.String(), nil
			},
			SeedUnrelated: func(root string) (func() error, error) {
				directory := filepath.Join(root, ".codex")
				if err := os.MkdirAll(directory, 0o755); err != nil {
					return nil, err
				}
				configPath := filepath.Join(directory, "config.toml")
				hooksPath := filepath.Join(directory, "hooks.json")
				const configEntry = `model = "shared-conformance"`
				const hooksEntry = `"description": "shared-conformance"`
				if err := os.WriteFile(configPath, []byte(configEntry+"\n"), 0o600); err != nil {
					return nil, err
				}
				if err := os.WriteFile(hooksPath, []byte("{"+hooksEntry+"}\n"), 0o600); err != nil {
					return nil, err
				}
				return func() error {
					config, err := os.ReadFile(configPath)
					if err != nil {
						return err
					}
					hooks, err := os.ReadFile(hooksPath)
					if err != nil {
						return err
					}
					if !strings.Contains(string(config), configEntry) || !strings.Contains(string(hooks), hooksEntry) {
						return errors.New("unrelated config entry changed")
					}
					return nil
				}, nil
			},
		})
	})

	t.Run("delivery outcome state machine", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the queue fixture is an executable POSIX shell script")
		}
		// Codex crosses its effect-start boundary by launching the native queue
		// subprocess. Exact command and receipt parsing remain profile tests.
		root := t.TempDir()
		connectortest.RunDeliveryOutcomeContract(t, func(t *testing.T, scenario connectortest.DeliveryScenario) connectortest.DeliveryResult {
			t.Helper()
			var binary string
			switch scenario {
			case connectortest.DeliveryBeforeEffectStartFailure:
				binary = filepath.Join(root, "missing")
			case connectortest.DeliveryReceiptRecorded:
				binary = writeConformanceQueueScript(t, root, "accepted", `printf x >> "$0.effect"
printf 'Queued message shared-receipt for thread %s.\n' "$3"`)
			case connectortest.DeliveryAfterEffectStartLoss:
				binary = writeConformanceQueueScript(t, root, "unknown", `printf x >> "$0.effect"
exec sleep 5`)
			default:
				t.Fatalf("unknown scenario %q", scenario)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			outcome := runNativeQueue(ctx, binary, testThreadID, "shared conformance")
			effectStarts := 0
			if data, err := os.ReadFile(binary + ".effect"); err == nil {
				effectStarts = len(data)
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			return connectortest.DeliveryResult{Outcome: outcome.state, RecordedReceipt: outcome.submissionID, EffectStarts: effectStarts}
		})
	})
}

func writeConformanceQueueScript(t *testing.T, root, name, body string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
