package runtime

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestDarwinDetachedServerDropsParentPipeMarker(t *testing.T) {
	t.Setenv("TEAMUP_PARENT_PIPE_FD", "4")
	command := exec.Command("teamup-core", "__server-child")
	configureServerChildCommand(command, t.TempDir(), false)
	if slices.ContainsFunc(command.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "TEAMUP_PARENT_PIPE_FD=")
	}) {
		t.Fatal("detached launch retained the parent's pipe marker")
	}
}
