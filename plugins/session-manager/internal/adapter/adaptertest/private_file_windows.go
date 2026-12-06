package adaptertest

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func CheckPrivateFile(t *testing.T, path string) {
	t.Helper()
	if err := project.CheckPrivatePath(path, false); err != nil {
		t.Fatal(err)
	}
}
