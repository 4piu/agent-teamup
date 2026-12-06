package localroom

import (
	"os"

	"github.com/4piu/agent-teamup/internal/project"
)

func privateDiagnosticFile(path string, _ os.FileInfo) bool {
	return project.CheckPrivatePath(path, false) == nil
}
