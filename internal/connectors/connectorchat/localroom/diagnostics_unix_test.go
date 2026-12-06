//go:build !windows

package localroom

import "os"

func privateDiagnosticFile(_ string, info os.FileInfo) bool {
	return info.Mode().Perm() == 0600
}
