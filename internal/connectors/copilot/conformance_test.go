package copilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

func TestCopilotSharedConnectorConformance(t *testing.T) {
	t.Run("bootstrap lifecycle", func(t *testing.T) {
		connectortest.RunBootstrapLifecycle(t, connectortest.BootstrapAdapter{
			Install: func(root, executable string) error {
				plan, err := PlanBootstrap(root, executable, "prj_00000000000000000000000000")
				if err != nil {
					return err
				}
				return ApplyBootstrap(root, plan)
			},
			Uninstall: func(root string) error {
				plan, err := PlanUnbootstrap(root)
				if err != nil {
					return err
				}
				return ApplyBootstrap(root, plan)
			},
			State: func(root string) (string, error) {
				data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(extensionRelativePath)))
				if errors.Is(err, os.ErrNotExist) {
					return "", nil
				}
				return string(data), err
			},
			SeedUnrelated: func(root string) (func() error, error) {
				path := filepath.Join(root, ".github", "extensions", "other", "extension.mjs")
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return nil, err
				}
				const content = "// connector conformance sentinel\n"
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					return nil, err
				}
				return func() error {
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					if string(data) != content {
						return errors.New("sentinel content changed")
					}
					return nil
				}, nil
			},
		})
	})

	t.Run("delivery outcome state machine", func(t *testing.T) {
		// This adapter exercises the Go bridge's effect-start and terminal
		// transitions only. Generated-extension tests prove session.send call
		// cardinality and SDK receipt handling; live evidence proves the native
		// Copilot boundary.
		connectortest.RunDeliveryOutcomeContract(t, func(t *testing.T, scenario connectortest.DeliveryScenario) connectortest.DeliveryResult {
			t.Helper()
			transport := &deliveryTransport{}
			room := deliveryTestRoom(transport)
			state := newBridgeState()
			claimed, err := state.claim(context.Background(), room)
			if err != nil || claimed["delivery"] == nil {
				t.Fatalf("claim = %#v, %v", claimed, err)
			}
			active := state.active
			effectStarts := 0
			switch scenario {
			case connectortest.DeliveryBeforeEffectStartFailure:
				err = state.finish(context.Background(), room, nativeFinishInput{
					Generation: state.generation, DeliveryID: active.Delivery.ID, Outcome: "failed",
				})
			case connectortest.DeliveryReceiptRecorded:
				if err = state.beginEffect(room, state.generation, active.Delivery.ID); err == nil {
					effectStarts++
					err = state.finish(context.Background(), room, nativeFinishInput{
						Generation: state.generation, DeliveryID: active.Delivery.ID,
						Outcome: "succeeded", NativeMessageID: "shared-native-receipt",
					})
				}
			case connectortest.DeliveryAfterEffectStartLoss:
				if err = state.beginEffect(room, state.generation, active.Delivery.ID); err == nil {
					effectStarts++
					state.settle(room)
				}
			default:
				t.Fatalf("unknown scenario %q", scenario)
			}
			if err != nil {
				t.Fatal(err)
			}
			transport.mu.Lock()
			defer transport.mu.Unlock()
			return connectortest.DeliveryResult{Outcome: transport.outcome, RecordedReceipt: transport.nativeID, EffectStarts: effectStarts}
		})
	})
}
