package hostservice

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewerDelivtraceCompletionOrders(t *testing.T) {
	for _, settledFirst := range []bool{false, true} {
		name := "handover-first"
		if settledFirst {
			name = "settlement-first"
		}
		t.Run(name, func(t *testing.T) {
			root := traceTestWorkspace(t)
			tr := newDeliveryTrace(root)
			tr.apps.Store("mem_a", "Codex")
			tr.received("mem_a", "req", "bat_one")
			if settledFirst {
				tr.settled("mem_a", "req", true, "")
			}
			tr.handedOver("mem_a", "req", nil)
			if !settledFirst {
				tr.settled("mem_a", "req", true, "")
			}
			tr.close()
			raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"land bat_one received", "prompt bat_one sent to Codex", "turn started for bat_one"} {
				if strings.Count(string(raw), want) != 1 {
					t.Errorf("expected exactly one %q; got:\n%s", want, raw)
				}
			}
		})
	}
}

func TestReviewerDelivtraceHostReasonPrivacy(t *testing.T) {
	root := traceTestWorkspace(t)
	tr := newDeliveryTrace(root)
	tr.apps.Store("mem_a", "Codex")
	tr.received("mem_a", "req", "bat_one")
	tr.handedOver("mem_a", "req", errors.New("provider error at /outside/project/private-transcript: token=PRIVATE_SENTINEL\nforged trace row"))
	tr.close()
	raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PRIVATE_SENTINEL") || strings.Contains(string(raw), "/outside/project") || strings.Contains(string(raw), "\nforged") {
		t.Fatalf("untrusted provider content in trace:\n%s", raw)
	}
}
