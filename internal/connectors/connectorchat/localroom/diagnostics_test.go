package localroom

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestConnectorDiagnosticSinkAppendsPrivateUTCLogAndKeepsLastTen(t *testing.T) {
	root := t.TempDir()
	r := &Room{options: Options{ProjectRoot: root}, attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004"}}
	for i := 0; i < 12; i++ {
		r.noteDeliverySchemaViolation(fmt.Sprintf("diagnostic %02d", i))
	}
	path := filepath.Join(root, ".teamup/logs/connectors", r.attachment.MemberID+".log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log mode = %v, %v", info, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 12 {
		t.Fatalf("log has %d lines", len(lines))
	}
	for i, line := range lines {
		stamp, text, ok := strings.Cut(line, " ")
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", stamp); !ok || err != nil || text != fmt.Sprintf("diagnostic %02d", i) {
			t.Fatalf("log line = %q", line)
		}
	}
	r.deliveryDiagnostics = nil
	recent := r.RecentProblems()
	if len(recent) != 10 || !strings.HasSuffix(recent[0], "diagnostic 11") || !strings.HasSuffix(recent[9], "diagnostic 02") {
		t.Fatalf("recent = %q", recent)
	}
}

func TestConnectorDiagnosticSinkUsesUnattachedPIDBeforeIdentity(t *testing.T) {
	root := t.TempDir()
	r := &Room{options: Options{ProjectRoot: root}}
	r.noteDeliverySchemaViolation("before attach")
	path := filepath.Join(root, ".teamup/logs/connectors", fmt.Sprintf("unattached-%d.log", os.Getpid()))
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), " before attach\n") {
		t.Fatalf("unattached log = %q, %v", data, err)
	}
}
