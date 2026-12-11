//go:build !windows

package webserver

import "testing"

func privateStopTestDirectory(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}
