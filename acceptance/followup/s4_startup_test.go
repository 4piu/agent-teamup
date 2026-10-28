//go:build acceptance

package followup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S4 startup arms of FUC-1 (A9 warn-and-start). The S3 interim stops the room on
// a broken member file at start until S4, so these run only when FU_STAGE=S4.
func s4Only(t *testing.T) {
	t.Helper()
	if os.Getenv("FU_STAGE") != "S4" {
		t.Skip("S4 startup arm (A9): runs with FU_STAGE=S4")
	}
}

// FUC-1e, at start (A9, A22): a defective override file is left out with its
// problem line and the room starts; its member reads the default.
func TestFUC1eDefectiveOverrideAtStartIsLeftOut(t *testing.T) {
	s4Only(t)
	r := newS3Room(t)
	f := r.f
	f.writeCfg("members/"+r.a.id+".json", "{ not json")
	f.down()
	f.up()
	if f.socket() == "" {
		t.Fatal("the room did not start with a defective member override")
	}
	shown, errOut, _ := f.run("config", "show")
	logs := readLogs(filepath.Join(f.teamup(), "logs"))
	if !strings.Contains(shown+errOut+logs, "members/"+r.a.id+".json") {
		t.Fatalf("neither `config show` nor the logs name the left-out file:\n%s%s", shown, errOut)
	}
	if got := f.bootstrapOf(r.a); got.Normal != defaultNormal {
		t.Fatalf("A reads %d, want the default %d", got.Normal, defaultNormal)
	}
}

// FUC-1m, member-file half (A22): no member-file problem ever refuses a start.
func TestFUC1mMemberFileProblemsNeverRefuseStart(t *testing.T) {
	s4Only(t)
	r := newS3Room(t)
	f := r.f
	f.down()
	f.writeCfg("members/"+r.a.id+".json", "{ not json")
	f.writeCfg("members/mem_0000000000000000000000000z.json", memberJSON("normal_delay_ms", "2000"))
	f.up()
	if f.socket() == "" {
		t.Fatal("a defective, or unknown, member file refused the start")
	}
}
