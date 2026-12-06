package hostservice

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewerDelivtraceAlphabeticReasonPrivacy(t *testing.T) {
	for _, mode := range []string{"refused", "dropped", "dropped-first"} {
		t.Run(mode, func(t *testing.T) {
			root := traceTestWorkspace(t)
			tr := newDeliveryTrace(root)
			tr.apps.Store("mem_a", "Codex")
			tr.received("mem_a", "req", "bat_one")
			reason := "provider rejected prompt Alice CANARYCONTENTBANANA"
			if mode == "refused" {
				tr.handedOver("mem_a", "req", errors.New(reason))
			} else if mode == "dropped" {
				tr.handedOver("mem_a", "req", nil)
				tr.settled("mem_a", "req", false, reason)
			} else {
				tr.settled("mem_a", "req", false, reason)
				tr.handedOver("mem_a", "req", nil)
			}
			tr.close()
			raw, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "CANARYCONTENTBANANA") || strings.Contains(string(raw), "Alice") {
				t.Fatalf("external plain-word content entered trace: %s", raw)
			}
		})
	}
}
func TestReviewerDelivtraceCausalOrder(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(map[bool]string{false: "sent-first", true: "settled-first"}[first], func(t *testing.T) {
			root := traceTestWorkspace(t)
			tr := newDeliveryTrace(root)
			tr.apps.Store("mem_a", "Codex")
			tr.received("mem_a", "req", "bat_one")
			if first {
				tr.settled("mem_a", "req", true, "")
			}
			tr.handedOver("mem_a", "req", nil)
			if !first {
				tr.settled("mem_a", "req", true, "")
			}
			tr.close()
			b, err := os.ReadFile(filepath.Join(root, ".teamup", "logs", "plugins", "teamup.session-manager.trace"))
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			r, p, q := strings.Index(s, "received"), strings.Index(s, "sent to"), strings.Index(s, "turn started")
			if r < 0 || p <= r || q <= p {
				t.Fatalf("wrong trace order: %s", s)
			}
		})
	}
}
