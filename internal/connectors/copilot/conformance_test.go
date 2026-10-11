package copilot

import (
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
}
