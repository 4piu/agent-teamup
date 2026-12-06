//go:build !windows

package connectorchat

import "os"

// BridgeParentMatches checks the native app that started the connector.
func BridgeParentMatches(pid int) bool {
	return pid == os.Getppid()
}
