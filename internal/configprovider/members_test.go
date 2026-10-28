package configprovider

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

const (
	memberA = "mem_00000000000000000000000000"
	memberB = "mem_00000000000000000000000004"
)

func roomSnapshot(t *testing.T, state State) settings.Snapshot {
	t.Helper()
	snapshot, err := settings.NewSnapshot(state.Room.Settings)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestMemberOverridesLoadAndGiveEachMemberItsOwnValues(t *testing.T) {
	root := newRoot(t)
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	p := open(t, root)
	state := p.Current()
	if got := state.Members[memberA]["normal_delay_ms"]; got != 2000 {
		t.Fatalf("A's override = %d, want 2000 (members=%v)", got, state.Members)
	}
	room := roomSnapshot(t, state)
	a, err := state.EffectiveFor(room, memberA)
	if err != nil || a.Values.NormalDelayMS != 2000 {
		t.Fatalf("A effective = %+v, %v", a, err)
	}
	b, err := state.EffectiveFor(room, memberB)
	if err != nil || b.Values.NormalDelayMS != room.Values.NormalDelayMS || b.Revision != room.Revision {
		t.Fatalf("B effective = %+v, %v; want the room values", b, err)
	}
}

func TestAnInvalidMemberFileIsRefusedNamingFileKeyAndReason(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"range":        {`{"format_version": 2, "normal_delay_ms": 99999999}`, "members/" + memberA + ".json: normal_delay_ms: "},
		"unknown key":  {`{"format_version": 2, "max_message_bytes": 1024}`, "members/" + memberA + ".json: max_message_bytes: "},
		"not a number": {`{"format_version": 2, "normal_delay_ms": "fast"}`, "members/" + memberA + ".json: normal_delay_ms: "},
		"not JSON":     {`{`, "members/" + memberA + ".json: "},
		"no format":    {`{"normal_delay_ms": 2000}`, "members/" + memberA + ".json: format_version: "},
		"wrong format": {`{"format_version": 1, "normal_delay_ms": 2000}`, "members/" + memberA + ".json: format_version: "},
	} {
		t.Run(name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, "members/"+memberA+".json", tc.body)
			_, problems := Open(root, Options{})
			if len(problems) != 1 || !strings.HasPrefix(problems[0].String(), tc.want) {
				t.Fatalf("problems = %v, want one starting %q", lines(problems), tc.want)
			}
		})
	}
	root := newRoot(t)
	put(t, root, "members/not-a-member-id.json", `{}`)
	if _, problems := Open(root, Options{}); len(problems) != 1 || !strings.Contains(problems[0].String(), "members/not-a-member-id.json") {
		t.Fatalf("a file whose name is not a member id = %v", lines(problems))
	}
}

func TestReloadAppliesAMemberFileAllOrNothingAndReportsOnlyThatMember(t *testing.T) {
	root := newRoot(t)
	var changes []Change
	p, problems := Open(root, Options{OnChange: func(c Change, _, _ State) { changes = append(changes, c) }})
	if len(problems) > 0 {
		t.Fatal(lines(problems))
	}
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	put(t, root, "members/"+memberB+".json", `{"format_version": 2, "low_delay_ms": 99999999999}`)
	if result := p.Reload(); result.Applied || len(result.Problems) != 1 {
		t.Fatalf("a bad member file must refuse the whole reload: %+v", result)
	}
	if len(p.Current().Members) != 0 {
		t.Fatal("a refused reload applied part of the files")
	}
	put(t, root, "members/"+memberB+".json", `{"format_version": 2, "low_delay_ms": 5000}`)
	if result := p.Reload(); !result.Applied {
		t.Fatalf("reload: %+v", result)
	}
	if len(changes) != 1 || strings.Join(changes[0].Members, ",") != memberA+","+memberB {
		t.Fatalf("change members = %v, want both new override files", changes)
	}
	// Editing only A's file moves only A's effective revision.
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 3000}`)
	if result := p.Reload(); !result.Applied {
		t.Fatalf("second reload: %+v", result)
	}
	if got := changes[len(changes)-1].Members; len(got) != 1 || got[0] != memberA {
		t.Fatalf("a change to A's file reported members %v, want only A", got)
	}
}

func TestMemberStateRepairsADismissedFileAndRefusesAnUnknownOne(t *testing.T) {
	root := newRoot(t)
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	put(t, root, "members/"+memberB+".json", `{"format_version": 2, "normal_delay_ms": 3000}`)
	p := open(t, root)
	states := map[string]MemberState{memberA: MemberDismissed, memberB: MemberActive}
	p.SetMemberState(func(id string) (MemberState, error) { return states[id], nil })
	// Phase 2 at start: a dismissed member's file is deleted and logged, an
	// unknown member's file is left out and logged, nothing refuses.
	states["mem_00000000000000000000000008"] = MemberUnknown
	put(t, root, "members/mem_00000000000000000000000008.json", `{"format_version": 2, "normal_delay_ms": 10}`)
	// (the unknown file arrived after Open: reload sees it)
	result := p.Reload()
	if result.Applied || len(result.Problems) != 1 || result.Problems[0].String() != "members/mem_00000000000000000000000008.json: not a member" {
		t.Fatalf("an unknown member's file must refuse the reload with the exact line: %+v %v", result, lines(result.Problems))
	}
	if err := os.Remove(filepath.Join(root, "members", "mem_00000000000000000000000008.json")); err != nil {
		t.Fatal(err)
	}
	result = p.Reload()
	if !result.Applied {
		t.Fatalf("reload after removing the unknown file: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(root, "members", memberA+".json")); !os.IsNotExist(err) {
		t.Fatalf("a dismissed member's file was not deleted: %v", err)
	}
	found := false
	for _, line := range result.Change.Lines {
		found = found || line == "members/"+memberA+".json: removed (member was removed)."
	}
	if !found {
		t.Fatalf("reload lines %v lack the removal line", result.Change.Lines)
	}
	if _, kept := p.Current().Members[memberB]; !kept {
		t.Fatal("an active member's file was dropped")
	}
}

func TestApplyMemberStateAtStartNeverRefuses(t *testing.T) {
	root := newRoot(t)
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	put(t, root, "members/"+memberB+".json", `{"format_version": 2, "normal_delay_ms": 3000}`)
	put(t, root, "members/mem_00000000000000000000000008.json", `{"format_version": 2, "low_delay_ms": 10}`)
	p := open(t, root)
	p.SetMemberState(func(id string) (MemberState, error) {
		switch id {
		case memberA:
			return MemberDismissed, nil
		case memberB:
			return MemberActive, nil
		}
		return MemberUnknown, nil
	})
	lines := p.ApplyMemberState()
	want := []string{
		"members/" + memberA + ".json: removed (member was removed).",
		"members/mem_00000000000000000000000008.json: not a member",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("lines = %v, want %v", lines, want)
	}
	state := p.Current()
	if _, ok := state.Members[memberA]; ok {
		t.Fatal("dismissed member kept")
	}
	if _, ok := state.Members["mem_00000000000000000000000008"]; ok {
		t.Fatal("an unknown member's file must apply nothing")
	}
	if _, ok := state.Members[memberB]; !ok {
		t.Fatal("an active member's file was dropped")
	}
	if _, err := os.Stat(filepath.Join(root, "members", "mem_00000000000000000000000008.json")); err != nil {
		t.Fatalf("an unknown member's file must stay on disk: %v", err)
	}
}

func TestDeleteMemberOverridesRemovesTheFileWithoutAMemberCheck(t *testing.T) {
	root := newRoot(t)
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	p := open(t, root)
	p.SetMemberState(func(string) (MemberState, error) { return MemberDismissed, nil })
	if err := p.DeleteMemberOverrides(memberA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "members", memberA+".json")); !os.IsNotExist(err) {
		t.Fatalf("file kept: %v", err)
	}
	if _, ok := p.Current().Members[memberA]; ok {
		t.Fatal("state kept the override")
	}
	if err := p.DeleteMemberOverrides(memberB); err != nil {
		t.Fatalf("deleting an absent file must be a no-op: %v", err)
	}
	if result := p.Reload(); result.Applied || len(result.Problems) != 0 {
		t.Fatalf("a reload after the delete saw a stale difference: %+v", result)
	}
}

// A name of member-ID form is read as one whatever its last character; the
// room then says whether it is a member.
func TestAFileNamedLikeAMemberIDButNonCanonicalIsNotAMember(t *testing.T) {
	root := newRoot(t)
	const ghost = "mem_0000000000000000000000000z"
	put(t, root, "members/"+ghost+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	p, problems := Open(root, Options{})
	if len(problems) != 0 {
		t.Fatalf("open: %v", lines(problems))
	}
	p.SetMemberState(func(string) (MemberState, error) { return MemberUnknown, nil })
	result := p.Reload()
	if result.Applied || len(result.Problems) != 1 || result.Problems[0].String() != "members/"+ghost+".json: not a member" {
		t.Fatalf("reload = %+v", result)
	}
}

// A failed membership check is not "not a member": a reload says the check
// failed, and a start leaves every file alone and says so.
func TestAFailedMembershipCheckIsNeverReportedAsNotAMember(t *testing.T) {
	root := newRoot(t)
	put(t, root, "members/"+memberA+".json", `{"format_version": 2, "normal_delay_ms": 2000}`)
	p := open(t, root)
	broken := errors.New("database is locked")
	p.SetMemberState(func(string) (MemberState, error) { return MemberUnknown, broken })
	result := p.Reload()
	if result.Applied || len(result.Problems) != 1 || strings.Contains(result.Problems[0].String(), "not a member") ||
		!strings.Contains(result.Problems[0].String(), "database is locked") {
		t.Fatalf("reload = %+v", result)
	}
	lines := p.ApplyMemberState()
	if len(lines) != 1 || strings.Contains(lines[0], "not a member") || !strings.Contains(lines[0], "database is locked") {
		t.Fatalf("start lines = %v", lines)
	}
	if _, err := os.Stat(filepath.Join(root, "members", memberA+".json")); err != nil {
		t.Fatalf("a failed check removed the file: %v", err)
	}
}
