//go:build acceptance

package followup

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// INSTRACE A-3 (AT-250, S-1): two real `teamup install --from <checkout>` runs
// in one scratch project, started together, 20 times. Every pair: each run
// finishes (exit 0) or is refused with the lifecycle lock's message (install.md
// §5.4 rule 2); neither ever reports a vanished build folder (`no such file or
// directory`) or a lock it could not take (`resource temporarily unavailable`).
// Env: IF_ENTRY (the candidate's launcher), IF_SOURCE (its checkout), and the
// FU_* core pin of the fixture.
func TestINSTRACEA3PairedInstalls(t *testing.T) {
	f := ifFixture(t)
	entry, source := ifEntry(t), ifSource(t)
	type result struct {
		out  []byte
		code int
		err  error
	}
	for pair := 1; pair <= 20; pair++ {
		start := make(chan struct{})
		results := make([]result, 2)
		var wg sync.WaitGroup
		for i := range results {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, entry, "install", "--from", source, "--core")
				cmd.Dir, cmd.Env = f.project, f.env
				<-start
				out, err := cmd.CombinedOutput()
				results[i].out = out
				if err != nil {
					if e, ok := err.(*exec.ExitError); ok {
						results[i].code = e.ExitCode()
					} else {
						results[i].err = err
					}
				}
			}()
		}
		close(start)
		wg.Wait()
		for i, r := range results {
			out := string(r.out)
			t.Logf("pair %d run %d: exit=%d err=%v output=%s", pair, i+1, r.code, r.err, strings.TrimSpace(out))
			if r.err != nil {
				t.Fatalf("pair %d run %d did not run: %v", pair, i+1, r.err)
			}
			for _, bad := range []string{"no such file or directory", "resource temporarily unavailable"} {
				if strings.Contains(out, bad) {
					t.Errorf("pair %d run %d: output contains %q\n%s", pair, i+1, bad, out)
				}
			}
			if r.code != 0 && !strings.Contains(strings.ToLower(out), "lock") {
				t.Errorf("pair %d run %d: exit %d is neither a finish nor the lifecycle lock's refusal\n%s", pair, i+1, r.code, out)
			}
		}
	}
}
