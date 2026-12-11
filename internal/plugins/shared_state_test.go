package plugins

import (
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/testenv"
)

func TestServicePathsWithSharedProjectState(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".teamup")
	if err := project.CreatePrivateDirectory(state); err != nil {
		t.Fatal(err)
	}
	testenv.MakeFixtureAccessible(t, state, 0o755)
	const pluginID = "teamup.fixture"
	t.Run("configuration", func(t *testing.T) {
		config := filepath.Join(state, "data", "plugins", pluginID)
		if err := ensurePluginConfigActive(root, pluginID, config); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("logs", func(t *testing.T) {
		log, err := openServiceLog(root, pluginID)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
