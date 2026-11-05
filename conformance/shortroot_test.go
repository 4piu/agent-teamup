package conformance

import (
	"os"
	"testing"
)

// socketRootBudget is the longest a test root may be, in bytes. A host binds a
// Unix socket at <root>/<project>/.teamup/runtime/host-link.sock; the longest
// project name here adds about 60 bytes, and sockaddr_un holds 107.
const socketRootBudget = 44

// shortTempDir makes a private directory whose path leaves room for the sockets
// a test's processes bind below it. It uses the system temporary directory
// (TMPDIR) when the new path fits the budget, so a long TMPDIR, such as one
// under a scratch folder, cannot push a socket path over the limit; otherwise
// it uses the first of /tmp, /dev/shm and /var/tmp that does. The directory is
// removed when the test ends.
func shortTempDir(t testing.TB, pattern string) string {
	t.Helper()
	// os.MkdirTemp appends up to 10 digits to the pattern.
	need := func(base string) bool { return len(base)+1+len(pattern)+10 <= socketRootBudget }
	for _, base := range []string{os.TempDir(), "/tmp", "/dev/shm", "/var/tmp"} {
		if !need(base) {
			continue
		}
		dir, err := os.MkdirTemp(base, pattern)
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	t.Fatalf("no short temporary directory: TMPDIR %q and the fallbacks cannot hold a path of %d bytes for pattern %q", os.TempDir(), socketRootBudget, pattern)
	return ""
}
