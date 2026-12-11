//go:build !windows

package plugininstall

import "testing"

// On Unix the test's permission change already makes the file writable.
func clearReadOnlyMark(testing.TB, string) {}
