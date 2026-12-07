//go:build acceptance

package followup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Only the startup cases with TEST_INVALID_MEMBER_SETTINGS=1 expect a bad member settings file to
// warn and let the room start.
func s4Only(t *testing.T) {
	t.Helper()
	if os.Getenv("TEST_INVALID_MEMBER_SETTINGS") != "1" {
		t.Skip("startup warning check requires TEST_INVALID_MEMBER_SETTINGS=1")
	}
}

// at start: a defective override file is left out with its
// Problem line and the room starts; its member reads the default.
func TestDefectiveOverrideAtStartIsLeftOut(t *testing.T) {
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

// Member-file half: no member-file problem ever refuses a start.
func TestMemberFileProblemsNeverRefuseStart(t *testing.T) {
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
