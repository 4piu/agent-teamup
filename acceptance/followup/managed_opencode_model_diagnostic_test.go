//go:build acceptance && managedagents && opencodemodeldiagnostic

package followup

// Optional investigation, excluded from ordinary acceptance collection.
// Invoke with tags "acceptance managedagents opencodemodeldiagnostic", -run TestManagedOpenCodeInvestigateBefore,
// and OPENCODE_MODEL_DIAGNOSTIC_EVIDENCE naming the explicitly assigned evidence directory.
import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagedOpenCodeInvestigateBefore(t *testing.T) {
	dir := os.Getenv("OPENCODE_MODEL_DIAGNOSTIC_EVIDENCE")
	if dir == "" || !filepath.IsAbs(dir) {
		t.Skip("investigation entrypoint: set OPENCODE_MODEL_DIAGNOSTIC_EVIDENCE to an absolute directory")
	}
	r := newManagedOpenCodeRoom(t)
	m, ses := r.createOC("model-investigate")
	s := r.mustWorkerServer(ses)
	get, stop := s.events()
	// Registered after the room's cleanups, so it runs before the session is deleted.
	t.Cleanup(func() {
		stop()
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "events.sse"), []byte(get()), 0o600)
		code, msgs := s.do(http.MethodGet, "/api/session/"+ses+"/message", nil)
		_ = os.WriteFile(filepath.Join(dir, "messages.json"), msgs, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "session-id.txt"), []byte(fmt.Sprintf("%s message-http=%d\n", ses, code)), 0o600)
		logs, _ := filepath.Glob(filepath.Join(r.f.project, ".teamup", "logs", "connectors", "*.log"))
		for _, l := range logs {
			if raw, err := os.ReadFile(l); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "connector-"+filepath.Base(l)), raw, 0o600)
			}
		}
	})
	r.ocTurn(m, ses, "Reply in the channel with exactly the word BEFORE-INSTALL and nothing else.", "BEFORE-INSTALL", false, 240*time.Second)
}
