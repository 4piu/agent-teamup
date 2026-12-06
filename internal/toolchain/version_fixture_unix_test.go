//go:build !windows

package toolchain

import (
	"os"
	"testing"
)

func writeVersionFixture(t *testing.T, binary string) {
	t.Helper()
	fixture := []byte("#!/bin/sh\nprintf '%s\\n' '{\"name\":\"teamup\",\"version\":\"1.2.3\",\"commit\":\"abc\",\"build_time\":\"now\"}'\n")
	if err := os.WriteFile(binary, fixture, 0o700); err != nil {
		t.Fatal(err)
	}
}
