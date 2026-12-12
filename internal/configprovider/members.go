package configprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/settings"
)

// MemberState is what the room knows of a member ID named by an override file.
type MemberState int

const (
	// MemberActive loads normally. It is also what an absent state function means.
	MemberActive MemberState = iota
	// MemberDismissed has a row but is gone from the room: its file is repaired.
	MemberDismissed
	// MemberUnknown never was a member: its file is a mistake to fix.
	MemberUnknown
)

// removedLine is shown when a dismissed member's file is deleted.
func removedLine(id string) string {
	return fmt.Sprintf("members/%s.json: removed (member was removed).", id)
}

func notAMemberProblem(id string) Problem {
	return Problem{File: "members/" + id + ".json", Reason: "not a member"}
}

// memberIDShape is a member ID by form only: a file for a name of this form
// that is no member is "not a member", whatever its last character.
var memberIDShape = regexp.MustCompile(`^mem_[0-9a-hjkmnp-tv-z]{26}$`)

// parseMemberFile reads one config/members/<member-id>.json: an object of
// override keys, each checked against the same range as the room-wide key.
func parseMemberFile(name string, data []byte, room settings.Snapshot) (string, map[string]int64, []Problem) {
	id := strings.TrimSuffix(path.Base(name), ".json")
	if !memberIDShape.MatchString(id) {
		return "", nil, []Problem{{File: name, Reason: "the file name must be a member ID (mem_ followed by 26 characters)"}}
	}
	fields, order, err := objectFields(data)
	if err != nil {
		return "", nil, []Problem{{File: name, Reason: err.Error()}}
	}
	overrides := map[string]int64{}
	var problems []Problem
	if raw, ok := fields["format_version"]; !ok {
		problems = append(problems, Problem{File: name, Key: "format_version", Reason: "is required (must be 2)"})
	} else if string(bytes.TrimSpace(raw)) != strconv.Itoa(FormatVersion) {
		problems = append(problems, Problem{File: name, Key: "format_version", Reason: "must be 2"})
	}
	for _, key := range order {
		if key == "format_version" {
			continue
		}
		allowed := false
		for _, name := range OverrideKeys {
			allowed = allowed || name == key
		}
		if !allowed {
			reason := "is not a setting a member can override"
			if why, removed := RemovedKeys[key]; removed {
				reason = why
			}
			problems = append(problems, Problem{File: name, Key: key, Reason: reason})
			continue
		}
		var value int64
		if json.Unmarshal(fields[key], &value) != nil {
			problems = append(problems, Problem{File: name, Key: key, Reason: "must be a whole number"})
			continue
		}
		overrides[key] = value
	}
	resolved := Room{Settings: room.Values.Settings(settings.Defaults().DormantProbeIntervalMS)}
	for key, value := range overrides {
		*settingPointer(&resolved, key) = value
	}
	for _, err := range resolved.ValidationErrors() {
		key, reason, _ := strings.Cut(err.Error(), " ")
		problems = append(problems, Problem{File: name, Key: key, Reason: reason})
	}
	if len(problems) > 0 {
		return "", nil, problems
	}
	return id, overrides, nil
}

// EffectiveFor is the room snapshot with one member's overrides applied. A
// member without a file gets the room values and their hash.
func (s State) EffectiveFor(room settings.Snapshot, memberID string) (settings.Snapshot, error) {
	return settings.EffectiveFor(room, s.Members[memberID])
}

func (s State) effectiveRevision(memberID string) string {
	room, err := settings.NewSnapshot(s.Room.Settings)
	if err != nil {
		return ""
	}
	effective, err := s.EffectiveFor(room, memberID)
	if err != nil {
		return ""
	}
	return effective.Revision
}

// membersChanged lists the members with an override file in either state whose
// effective revision differs.
func membersChanged(old, next State) []string {
	ids := map[string]bool{}
	for id := range old.Members {
		ids[id] = true
	}
	for id := range next.Members {
		ids[id] = true
	}
	var out []string
	for id := range ids {
		if old.effectiveRevision(id) != next.effectiveRevision(id) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SetMemberState installs the function that says what each member ID is. It is
// set once the database is open (the second phase of a start); until then every
// ID reads as active.
func (p *Provider) SetMemberState(state func(id string) (MemberState, error)) {
	p.mu.Lock()
	p.memberState = state
	p.mu.Unlock()
}

// memberOf asks what an ID is. An error means the room could not tell; it is
// never read as "unknown".
func (p *Provider) memberOf(id string) (MemberState, error) {
	if p.memberState == nil {
		return MemberActive, nil
	}
	return p.memberState(id)
}

func checkFailedProblem(id string, err error) Problem {
	return Problem{File: "members/" + id + ".json", Reason: "could not check whether this is a member: " + err.Error()}
}

// removeMemberFile deletes config/members/<id>.json; an absent file is fine.
func (p *Provider) removeMemberFile(id string) error {
	err := os.Remove(filepath.Join(p.root, "members", id+".json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// forgetMemberLocked drops a member's file from the loaded state.
func (p *Provider) forgetMemberLocked(id string) {
	name := "members/" + id + ".json"
	delete(p.state.Members, id)
	delete(p.state.files, name)
	delete(p.digests, name)
	p.state.Revision = Revision(p.state.files)
}

// ApplyMemberState is the second phase of a start. It never refuses: a
// dismissed member's file is deleted, an unknown ID's file is left on disk but
// out of the loaded state, and one line per file says what happened.
func (p *Provider) ApplyMemberState() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := []string{}
	names, listErr := listFiles(p.root, p.pluginSelections)
	if listErr != nil {
		return []string{listErr.Error()}
	}
	for _, name := range names {
		if strings.HasPrefix(name, "members/") {
			id := strings.TrimSuffix(path.Base(name), ".json")
			if memberIDShape.MatchString(id) {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	var lines []string
	for _, id := range ids {
		state, checkErr := p.memberOf(id)
		if checkErr != nil {
			// Leave the file; the start goes on without it applied.
			delete(p.state.Members, id)
			problem := checkFailedProblem(id, checkErr)
			lines = append(lines, problem.String())
			p.state.Problems = append(p.state.Problems, problem)
			continue
		}
		switch state {
		case MemberDismissed:
			if err := p.removeMemberFile(id); err != nil {
				lines = append(lines, fmt.Sprintf("members/%s.json: could not be removed: %v", id, err))
				delete(p.state.Members, id)
				continue
			}
			p.forgetMemberLocked(id)
			kept := p.state.Problems[:0]
			for _, problem := range p.state.Problems {
				if problem.File != "members/"+id+".json" {
					kept = append(kept, problem)
				}
			}
			p.state.Problems = kept
			lines = append(lines, removedLine(id))
		case MemberUnknown:
			// Applies nothing; the file stays so it can be fixed or deleted.
			delete(p.state.Members, id)
			problem := notAMemberProblem(id)
			lines = append(lines, problem.String())
			p.state.Problems = append(p.state.Problems, problem)
		}
	}
	return lines
}

// DeleteMemberOverrides removes a member's file once the member is gone. It
// does not ask who the member is, so it works for one just dismissed, and a
// missing file is a no-op.
func (p *Provider) DeleteMemberOverrides(id string) error {
	p.nmu.Lock()
	defer p.nmu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.removeMemberFile(id); err != nil {
		return err
	}
	if _, loaded := p.state.files["members/"+id+".json"]; loaded {
		p.forgetMemberLocked(id)
	}
	return nil
}

// repairMembersLocked settles override files against the room's members before
// a reload is judged. An unknown ID refuses the whole reload; a dismissed
// member's file is deleted and the folder is read again.
func (p *Provider) repairMembersLocked(next State, digests map[string]string, problems []Problem, selections map[string]string) (State, map[string]string, []Problem, []string) {
	if p.memberState == nil {
		return next, digests, problems, nil
	}
	files := map[string]bool{}
	for file := range next.files {
		files[file] = true
	}
	for _, problem := range problems {
		files[problem.File] = true
	}
	ids := []string{}
	for file := range files {
		if strings.HasPrefix(file, "members/") {
			id := strings.TrimSuffix(path.Base(file), ".json")
			if memberIDShape.MatchString(id) {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	var extra []Problem
	dismissed := map[string]bool{}
	for _, id := range ids {
		member, err := p.memberOf(id)
		if err != nil {
			extra = append(extra, checkFailedProblem(id, err))
			continue
		}
		switch member {
		case MemberUnknown:
			extra = append(extra, notAMemberProblem(id))
		case MemberDismissed:
			dismissed[id] = true
		}
	}
	kept := []Problem{}
	for _, problem := range problems {
		id := strings.TrimSuffix(path.Base(problem.File), ".json")
		if !strings.HasPrefix(problem.File, "members/") || !dismissed[id] {
			kept = append(kept, problem)
		}
	}
	kept = append(kept, extra...)
	if len(kept) > 0 || len(dismissed) == 0 {
		return next, digests, kept, nil
	}
	var repaired []string
	for _, id := range ids {
		if dismissed[id] {
			if err := p.removeMemberFile(id); err != nil {
				return next, digests, []Problem{{File: "members/" + id + ".json", Reason: "could not be removed: " + err.Error()}}, nil
			}
			repaired = append(repaired, removedLine(id))
		}
	}
	next, digests, problems = load(p.root, p.opts, selections)
	return next, digests, problems, repaired
}
