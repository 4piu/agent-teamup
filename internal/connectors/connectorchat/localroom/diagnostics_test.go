package localroom

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestConnectorDiagnosticSinkAppendsPrivateUTCLogAndKeepsLastTen(t *testing.T) {
	root := diagnosticProject(t)
	r := &Room{options: Options{ProjectRoot: root}, attachment: connectorchat.Attachment{MemberID: "mem_00000000000000000000000004"}}
	defer r.closeDiagnosticLog()
	for i := 0; i < 12; i++ {
		r.noteDeliverySchemaViolation(fmt.Sprintf("diagnostic %02d", i))
	}
	path := filepath.Join(root, ".teamup/logs/connectors", r.attachment.MemberID+".log")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || !privateDiagnosticFile(path, info) {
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

func TestConnectorDiagnosticSinkUsesSharedUnattachedBeforeIdentity(t *testing.T) {
	root := diagnosticProject(t)
	r := &Room{options: Options{ProjectRoot: root}}
	defer r.closeDiagnosticLog()
	r.noteDeliverySchemaViolation("before attach")
	path := filepath.Join(root, ".teamup/logs/connectors", "unattached.log")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), " before attach\n") {
		t.Fatalf("unattached log = %q, %v", data, err)
	}
}

func TestRecentProblemsKeepsRepeatedHistoryAlongsideActiveWarning(t *testing.T) {
	r := &Room{options: Options{ProjectRoot: t.TempDir()}}
	defer r.closeDiagnosticLog()
	const warning = "OpenCode didn't accept the mail: storage refused."
	for range 12 {
		r.noteDeliverySchemaViolation(warning)
	}
	recent := r.RecentProblems()
	if len(recent) != 11 || recent[0] != warning {
		t.Fatalf("want active warning followed by ten history lines, got %q", recent)
	}
	var newer time.Time
	for i, line := range recent[1:] {
		stamp, text, ok := strings.Cut(line, " ")
		at, err := time.Parse("2006-01-02T15:04:05.000Z", stamp)
		if !ok || err != nil || text != warning {
			t.Fatalf("history line %d = %q, timestamp error: %v", i, line, err)
		}
		if i > 0 && at.After(newer) {
			t.Fatalf("history is not newest first: %q", recent[1:])
		}
		newer = at
	}
}

func TestConnectorLogFailureWarnsOnceUntilRecovery(t *testing.T) {
	root := diagnosticProject(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestConnectorLogFailureHelper$")
	cmd.Env = append(os.Environ(), "TEAMUP_DIAGNOSTIC_HELPER="+root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper: %v; %s", err, out)
	}
	if strings.Count(string(out), "Couldn't write ") != 2 {
		t.Fatalf("expected one warning per failed period: %s", out)
	}
}
func TestConnectorLogFailureHelper(t *testing.T) {
	root := os.Getenv("TEAMUP_DIAGNOSTIC_HELPER")
	if root == "" {
		return
	}
	r := &Room{options: Options{ProjectRoot: root}}
	defer r.closeDiagnosticLog()
	path := filepath.Join(root, ".teamup/logs/connectors/unattached.log")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	r.LogDiagnostic("failed one")
	r.LogDiagnostic("failed two")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.LogDiagnostic("recovered")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	r.LogDiagnostic("failed again")
	r.LogDiagnostic("failed again twice")
}

func TestUnattachedDiagnosticsKeepDefaultsUntilFirstAttachment(t *testing.T) {
	root := diagnosticProject(t)
	r := &Room{options: Options{ProjectRoot: root}}
	defer r.closeDiagnosticLog()
	p := settings.Defaults()
	p.LogMaxBytes = 65536
	r.session.settings.Values = settings.RoomValuesFrom(p)
	r.LogDiagnostic(strings.Repeat("x", 70000))
	path := filepath.Join(root, ".teamup/logs/connectors/unattached.log")
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("unattached used room policy: %v", err)
	}
}

func diagnosticProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	return root
}
