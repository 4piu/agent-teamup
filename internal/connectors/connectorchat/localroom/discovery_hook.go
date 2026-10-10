package localroom

import (
	"context"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// ReplaceDiscoveryForTest swaps the server discovery that connect uses, so
// adapter tests can prove which mode their real room constructors pick. It
// returns the restore function. It is for tests only.
func ReplaceDiscoveryForTest(probe, ensure func(context.Context, string) (runtimecore.Status, error)) (restore func()) {
	originalProbe, originalEnsure := probeRuntime, ensureRuntime
	probeRuntime, ensureRuntime = probe, ensure
	return func() { probeRuntime, ensureRuntime = originalProbe, originalEnsure }
}
