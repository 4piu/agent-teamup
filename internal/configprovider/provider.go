package configprovider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/internal/settings"

	"github.com/4piu/agent-teamup/internal/project"
)

// Validator checks the content of a templates or plugin section. It returns
// one problem per refused key; File is filled in by the provider.
type Validator func(data []byte) []Problem

// State is everything loaded from the folder at one revision.
type State struct {
	Revision string
	Room     Room
	// Saved names the keys settings.json sets explicitly.
	Saved        map[string]bool
	Templates    []byte
	templateHost string
	Plugins      map[string][]byte
	Instructions map[string]string
	// Members holds each member's overrides, keyed by member ID, from
	// config/members/<id>.json. It carries only the override keys.
	Members      map[string]map[string]int64
	Problems     []Problem
	HostProblems map[string]string
	files        map[string][]byte
	// unloadedFiles identifies declared files excluded by a bundle problem.
	unloadedFiles map[string]bool
}

// Files returns a copy of every file's relative name and content.
func (s State) Files() map[string][]byte {
	out := make(map[string][]byte, len(s.files))
	for name, data := range s.files {
		out[name] = append([]byte(nil), data...)
	}
	return out
}

// Change is what a reload or write moved: the new revision, the sections that
// changed, and one line per changed key.
type Change struct {
	// PluginLoad is a pre-start load; notification must not start other plugins.
	PluginLoad bool
	Revision   string
	Sections   []string
	Lines      []string
	// Members names the members whose effective settings changed and who have
	// (or had) an override file, in ID order. Members without a file learn of a
	// room-wide change from the room-wide event.
	Members []string
}

type Options struct {
	// PluginSelections identifies selected immutable bundles for pre-start loads.
	PluginSelections func() (map[string]string, error)
	// Validators check templates ("templates") and plugin files ("plugins/<id>").
	Validators         map[string]Validator
	HostSchemas        func(file string) (HostSchema, bool)
	HostSchemaFiles    func() []string
	HostSchemaProblems func() []Problem
	// OnChange receives every applied reload or section write, once, after the
	// files and the running state are updated, in order, and without the
	// provider's lock held. It gets the saved state and the running state.
	// Instruction writes made with WriteInstruction do not call it: the writer
	// already holds the room's own record of them.
	OnChange func(change Change, saved, running State)
}

// Result is the outcome of a reload.
type Result struct {
	Applied  bool
	Change   Change
	Revision string
	Problems []Problem
}

var (
	// ErrEdited means a file changed on disk since the last load.
	ErrEdited = errors.New("The configuration files were edited. Run teamup config reload first.")
	// ErrStale means the caller's revision is not the current one.
	ErrStale = errors.New("The configuration changed. Reload it and try again.")
)

// Provider owns the folder. Reloads and writes are serialized.
type Provider struct {
	root string
	opts Options

	// nmu serializes notifications in the order changes were applied. It is
	// taken before mu and held while OnChange runs; mu is not.
	nmu              sync.Mutex
	mu               sync.Mutex
	state            State
	running          State // start-only keys keep the value the room started with
	digests          map[string]string
	pluginSelections map[string]string

	failHook    func(stage string) error
	memberState func(id string) (MemberState, error)
}

// Open loads the folder, creating it empty when missing. Whole-settings
// failures refuse; other problems are reported in the applied state.
func Open(root string, opts Options) (*Provider, []Problem) {
	if err := ensureRoot(root); err != nil {
		return nil, []Problem{{File: ".", Reason: err.Error()}}
	}
	selections, err := selectedPlugins(opts)
	if err != nil {
		return nil, []Problem{{File: "toolchain.json", Reason: err.Error()}}
	}
	state, digests, problems := load(root, opts, selections)
	if fatal := Refusals(problems); len(fatal) > 0 {
		return nil, fatal
	}
	state.Problems = append(state.Problems, problems...)
	state.Problems = append(state.Problems, oldPluginFolderProblem(root)...)
	return &Provider{root: root, opts: opts, state: state, running: state, digests: digests, pluginSelections: selections}, nil
}

// Check loads the folder without creating anything, for a stopped room.
func Check(root string, validators map[string]Validator) (State, []Problem) {
	state, _, problems := load(root, Options{Validators: validators}, nil)
	state.Problems = append(state.Problems, oldPluginFolderProblem(root)...)
	return state, problems
}

func selectedPlugins(opts Options) (map[string]string, error) {
	if opts.PluginSelections != nil {
		return opts.PluginSelections()
	}
	return nil, nil
}

func pluginFilesFor(selections map[string]string) map[string]string {
	files := make(map[string]string, len(selections))
	for id := range selections {
		files[PluginFile(id)] = id
	}
	return files
}

func load(root string, opts Options, selections map[string]string) (State, map[string]string, []Problem) {
	names, err := listFiles(root, selections)
	if err != nil {
		return State{Room: DefaultRoom()}, nil, []Problem{{File: ".", Reason: err.Error()}}
	}
	state, digests, problems := loadSelectedFiles(names, func(name string) ([]byte, bool, error) { return readChecked(root, name) }, opts, selections)
	return state, digests, problems
}

func loadSelectedFiles(names []string, read func(string) ([]byte, bool, error), opts Options, selections map[string]string) (State, map[string]string, []Problem) {
	// Cross-field member bounds depend on the resolved room, even when the
	// caller enumerated members before settings.json. Each file is read once.
	names = append([]string(nil), names...)
	sort.SliceStable(names, func(i, j int) bool { return names[i] == settingsFile && names[j] != settingsFile })
	validators, bundleProblems, hostProblems, skipped, templates := schemaValidators(opts)
	var problems []Problem
	state := State{Room: DefaultRoom(), Saved: map[string]bool{}, Plugins: map[string][]byte{}, Instructions: map[string]string{}, Members: map[string]map[string]int64{}, files: map[string][]byte{}, HostProblems: hostProblems, Problems: bundleProblems, unloadedFiles: skipped}
	state.templateHost = templates.Host
	if state.templateHost != "" && !skipped[templatesFile] {
		state.Templates = templates.Defaults
		if state.Templates == nil {
			state.Templates = []byte("{}")
		}
	}
	digests := map[string]string{}
	pluginFiles := pluginFilesFor(selections)
	for _, name := range names {
		data, present, err := read(name)
		if err != nil {
			if !skipped[name] {
				problems = append(problems, Problem{File: name, Reason: err.Error()})
			}
			continue
		}
		if !present {
			continue
		}
		state.files[name] = data
		digests[name] = digest(data)
		if skipped[name] {
			continue
		}
		switch {
		case name == settingsFile:
			room, saved, ps := decodeSettings(data)
			problems = append(problems, ps...)
			state.Room, state.Saved = room, saved
		case name == templatesFile:
			validate := validators["templates"]
			if validate == nil {
				state.Problems = append(state.Problems, Problem{File: name, Reason: "not used (no installed host declares it)."})
			}
			ps := checkJSONSection(name, data, validate)
			problems = append(problems, ps...)
			if validate != nil && len(ps) == 0 {
				state.Templates = overlayTemplates(templates.Defaults, data)
			}
		case pluginFiles[name] != "":
			id := pluginFiles[name]
			state.Plugins[id] = data
			ps := checkJSONSection(name, data, validators["plugins/"+id])
			problems = append(problems, ps...)
			if len(ps) > 0 {
				delete(state.Plugins, id)
			}
		case strings.HasPrefix(name, "members/"):
			base, err := settings.NewSnapshot(state.Room.Settings)
			if err != nil {
				problems = append(problems, Problem{File: name, Reason: err.Error()})
				continue
			}
			id, overrides, ps := parseMemberFile(name, data, base)
			problems = append(problems, ps...)
			if len(ps) == 0 {
				state.Members[id] = overrides
			}
		default:
			if reason := checkInstruction(data); reason != "" {
				problems = append(problems, Problem{File: name, Reason: reason})
			} else if len(data) > 0 {
				state.Instructions[name] = string(data)
			}
		}
	}
	state.Revision = Revision(state.files)
	return state, digests, problems
}

func checkJSONSection(name string, data []byte, validate Validator) []Problem {
	if _, _, err := objectFields(data); err != nil {
		return []Problem{{File: name, Reason: err.Error()}}
	}
	if validate == nil {
		return nil
	}
	var out []Problem
	for _, p := range validate(data) {
		p.File = name
		out = append(out, p)
	}
	return out
}

func decodeSettings(data []byte) (Room, map[string]bool, []Problem) {
	room, saved := DefaultRoom(), map[string]bool{}
	fields, order, err := objectFields(data)
	if err != nil {
		return room, saved, []Problem{{File: settingsFile, Reason: err.Error()}}
	}
	var problems []Problem
	for _, name := range order {
		if why, removed := RemovedKeys[name]; removed {
			problems = append(problems, Problem{File: settingsFile, Key: name, Reason: why, Kind: KeyProblem})
			continue
		}
		key, ok := keyByName(name)
		if !ok {
			problems = append(problems, Problem{File: settingsFile, Key: name, Reason: "unknown key", Kind: KeyProblem})
			continue
		}
		if reason := applyKey(&room, key, fields[name]); reason != "" {
			problems = append(problems, Problem{File: settingsFile, Key: name, Reason: reason, Kind: KeyProblem})
			continue
		}
		saved[name] = true
	}
	if _, ok := fields["format_version"]; !ok {
		problems = append(problems, Problem{File: settingsFile, Key: "format_version", Reason: fmt.Sprintf("is required and must be %d", FormatVersion), Kind: KeyProblem})
	}
	// Range problems are reported too, one per key, even when other keys have
	// problems: a key that failed to decode keeps its default and passes.
	defaults := DefaultRoom()
	for range Keys {
		err := room.Settings.Validate()
		if err == nil {
			break
		}
		key, rest, _ := strings.Cut(err.Error(), " ")
		target, known := settingPointer(&room, key), settingPointer(&defaults, key)
		if _, isKey := keyByName(key); !isKey || target == nil || known == nil || *target == *known {
			problems = append(problems, Problem{File: settingsFile, Reason: err.Error()})
			break
		}
		problems = append(problems, Problem{File: settingsFile, Key: key, Reason: rest, Kind: KeyProblem})
		*target = *known
	}
	return room, saved, problems
}

// Current returns the saved state.
func (p *Provider) Current() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state
}

// Running returns the state the room applies: the saved state, except that
// start-only keys keep the value the room started with.
func (p *Provider) Running() State {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runningLocked(p.state)
}

func (p *Provider) runningLocked(saved State) State {
	out := saved
	for _, key := range Keys {
		if key.StartOnly {
			out.Room = withKey(out.Room, p.running.Room, key.Name)
		}
	}
	return out
}

func withKey(dst, src Room, name string) Room {
	if name == "on_demand" {
		dst.OnDemand = src.OnDemand
		return dst
	}
	if d, s := settingPointer(&dst, name), settingPointer(&src, name); d != nil && s != nil {
		*d = *s
	}
	return dst
}

// SetFailHook installs a test-only hook that can fail the writer at a stage:
// "before-sync", "before-rename" or "after-rename".
func (p *Provider) SetFailHook(hook func(stage string) error) {
	p.mu.Lock()
	p.failHook = hook
	p.mu.Unlock()
}

// Reload re-reads everything. Configuration file defects refuse atomically;
// broken bundles' declarations are excluded while other configuration applies.
func (p *Provider) Reload() Result {
	p.nmu.Lock()
	defer p.nmu.Unlock()
	p.mu.Lock()
	selections, err := selectedPlugins(p.opts)
	if err != nil {
		revision := p.state.Revision
		p.mu.Unlock()
		return Result{Revision: revision, Problems: append([]Problem{{File: "toolchain.json", Reason: err.Error()}}, oldPluginFolderProblem(p.root)...)}
	}
	next, digests, problems := load(p.root, p.opts, selections)
	var repaired []string
	next, digests, problems, repaired = p.repairMembersLocked(next, digests, problems, selections)
	notices := oldPluginFolderProblem(p.root)
	if len(problems) > 0 {
		revision := p.state.Revision
		p.mu.Unlock()
		return Result{Problems: append(problems, notices...), Revision: revision}
	}
	previousProblems := p.state.Problems
	if last := len(previousProblems) - 1; last >= 0 && previousProblems[last].File == oldPluginFolder {
		previousProblems = previousProblems[:last]
	}
	templatesChanged := !bytes.Equal(next.Templates, p.state.Templates)
	unchanged := next.Revision == p.state.Revision && !templatesChanged && len(repaired) == 0 && slices.Equal(previousProblems, next.Problems)
	next.Problems = append(next.Problems, notices...)
	if unchanged {
		p.state.Problems = next.Problems
		p.state.templateHost = next.templateHost
		p.pluginSelections = selections
		change := Change{Revision: p.state.Revision}
		for _, notice := range notices {
			change.Lines = append(change.Lines, notice.String())
		}
		p.mu.Unlock()
		return Result{Revision: change.Revision, Change: change}
	}
	change := p.diffLocked(p.state, next, selections)
	if next.Revision == p.state.Revision && !templatesChanged {
		change = Change{Revision: next.Revision}
	}
	change.Lines = append(change.Lines, repaired...)
	for _, problem := range next.Problems {
		change.Lines = append(change.Lines, problem.String())
	}
	if next.Revision == p.state.Revision && len(repaired) > 0 {
		change.Sections = append(change.Sections, "members")
	}
	p.state, p.digests = next, digests
	p.pluginSelections = selections
	saved, running := p.state, p.runningLocked(p.state)
	p.mu.Unlock()
	p.notify(change, saved, running)
	return Result{Applied: true, Change: change, Revision: next.Revision}
}

func (p *Provider) notify(change Change, saved, running State) {
	if p.opts.OnChange != nil {
		p.opts.OnChange(change, saved, running)
	}
}

func (p *Provider) diffLocked(old, next State, selections map[string]string) Change {
	change := Change{Revision: next.Revision}
	sections := map[string]bool{}
	startOnly := map[string]bool{}
	for _, key := range Keys {
		startOnly[key.Name] = key.StartOnly
		before, after := old.Room.Value(key.Name), next.Room.Value(key.Name)
		if jsonText(before) != jsonText(after) {
			line := fmt.Sprintf("%s: %s: %s -> %s", settingsFile, key.Name, jsonText(before), jsonText(after))
			if key.StartOnly {
				line += " (applies at next start)"
			}
			change.Lines = append(change.Lines, line)
			sections["settings"] = true
		}
	}
	names := map[string]bool{}
	for name := range old.files {
		names[name] = true
	}
	for name := range next.files {
		names[name] = true
	}
	sorted := make([]string, 0, len(names))
	for name := range names {
		if name != settingsFile {
			sorted = append(sorted, name)
		}
	}
	sort.Strings(sorted)
	pluginFiles := pluginFilesFor(p.pluginSelections)
	for file, id := range pluginFilesFor(selections) {
		pluginFiles[file] = id
	}
	for _, name := range sorted {
		_, had := old.files[name]
		_, has := next.files[name]
		if had == has && bytes.Equal(old.files[name], next.files[name]) {
			continue
		}
		verb := "changed"
		switch {
		case !had && has:
			verb = "added"
		case had && !has:
			verb = "removed"
		}
		if next.unloadedFiles[name] {
			verb = "not applied; the host is not loaded."
		}
		change.Lines = append(change.Lines, fmt.Sprintf("%s: %s", name, verb))
		sections[sectionOf(name, pluginFiles)] = true
	}
	if !sections["templates"] && !bytes.Equal(old.Templates, next.Templates) {
		sections["templates"] = true
		change.Lines = append(change.Lines, templatesFile+": applied choices changed")
	}
	// A settings.json edit that moved no resolved value (for example an
	// explicit default) still changed the file, so the revision moves.
	if len(change.Lines) == 0 {
		change.Lines = append(change.Lines, settingsFile+": changed")
		sections["settings"] = true
	}
	for s := range sections {
		change.Sections = append(change.Sections, s)
	}
	sort.Strings(change.Sections)
	change.Members = membersChanged(old, next)
	return change
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// WriteSection merges values into one section's file: "settings",
// "templates" or "plugins/<id>". It is all or nothing.
func (p *Provider) WriteSection(section, expectedRevision string, values map[string]json.RawMessage) (Change, []Problem, error) {
	p.nmu.Lock()
	defer p.nmu.Unlock()
	p.mu.Lock()
	name, err := sectionFile(section, p.pluginSelections)
	if err != nil {
		p.mu.Unlock()
		return Change{}, nil, err
	}
	if err := p.checkDigestsLocked(); err != nil {
		p.mu.Unlock()
		return Change{}, nil, err
	}
	if expectedRevision != p.state.Revision {
		p.mu.Unlock()
		return Change{}, nil, ErrStale
	}
	merged, err := mergeValues(p.state.files[name], values, section == "settings")
	if err != nil {
		p.mu.Unlock()
		if name == templatesFile {
			return Change{}, []Problem{{File: name, Reason: err.Error()}}, err
		}
		return Change{}, nil, err
	}
	change, problems, err := p.commitLocked(name, merged)
	if err != nil || len(problems) > 0 {
		p.mu.Unlock()
		return Change{}, problems, err
	}
	saved, running := p.state, p.runningLocked(p.state)
	p.mu.Unlock()
	p.notify(change, saved, running)
	return change, nil, nil
}

// WriteInstruction replaces one instruction file; empty text deletes it.
func (p *Provider) WriteInstruction(name, text string) (Change, error) {
	if name != roomInstrFile && !(strings.HasPrefix(name, "instructions/channels/") && strings.HasSuffix(name, ".md") && path.Base(name) == name[len("instructions/channels/"):]) {
		return Change{}, fmt.Errorf("%s is not an instruction file", name)
	}
	if reason := checkInstruction([]byte(text)); reason != "" {
		return Change{}, errors.New(name + ": " + reason)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkDigestsLocked(); err != nil {
		return Change{}, err
	}
	var data []byte
	if text != "" {
		data = []byte(text)
	}
	change, _, err := p.commitLocked(name, data)
	return change, err
}

// DeleteFile removes an instruction file after its channel is deleted.
func (p *Provider) DeleteFile(name string) error {
	_, err := p.WriteInstruction(name, "")
	return err
}

func sectionFile(section string, selections map[string]string) (string, error) {
	switch {
	case section == "settings":
		return settingsFile, nil
	case section == "templates":
		return templatesFile, nil
	case strings.HasPrefix(section, "plugins/"):
		id := strings.TrimPrefix(section, "plugins/")
		if _, exists := selections[id]; exists {
			return PluginFile(id), nil
		}
	}
	return "", fmt.Errorf("unknown section %q", section)
}

func validID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if !(r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			return false
		}
	}
	return true
}

func mergeValues(existing []byte, values map[string]json.RawMessage, settingsFile bool) ([]byte, error) {
	fields := map[string]json.RawMessage{}
	if len(existing) > 0 {
		var err error
		if fields, _, err = objectFields(existing); err != nil {
			return nil, err
		}
	}
	for key, raw := range values {
		fields[key] = raw
	}
	if settingsFile {
		fields["format_version"] = json.RawMessage(fmt.Sprint(FormatVersion))
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// FilesEdited reports whether disk differs from the last successful load or
// write. Read and enumeration failures also mean there is something to load.
func (p *Provider) FilesEdited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checkDigestsLocked() != nil
}

// checkDigestsLocked compares the files on disk with the last load, so a
// created, deleted or edited file counts as a change.
func (p *Provider) checkDigestsLocked() error {
	selections, err := selectedPlugins(p.opts)
	if err != nil {
		return err
	}
	names, err := listFiles(p.root, selections)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, name := range names {
		data, present, err := readChecked(p.root, name)
		if err != nil || !present {
			return ErrEdited
		}
		seen[name] = true
		if p.digests[name] != digest(data) {
			return ErrEdited
		}
	}
	for name := range p.digests {
		if !seen[name] {
			return ErrEdited
		}
	}
	return nil
}

// commitLocked writes one file (or deletes it when data is empty), then
// checks the whole result; on any problem the file is restored.
func (p *Provider) commitLocked(name string, data []byte) (Change, []Problem, error) {
	// Validate the end state in memory first: a refused write touches nothing.
	candidate := map[string][]byte{}
	for n, d := range p.state.files {
		candidate[n] = d
	}
	if len(data) == 0 {
		delete(candidate, name)
	} else {
		candidate[name] = data
	}
	next, problems := stateFromFiles(candidate, p.opts, p.pluginSelections)
	// A template write must leave a valid template file. Problems in other
	// existing files refuse a write only when it introduces them.
	_, present := stateFromFiles(p.state.files, p.opts, p.pluginSelections)
	known := map[Problem]bool{}
	for _, pr := range present {
		known[pr] = true
	}
	var added []Problem
	for _, pr := range problems {
		if !known[pr] || name == templatesFile && pr.File == templatesFile {
			added = append(added, pr)
		}
	}
	if len(added) > 0 {
		lines := make([]string, len(added))
		for i, pr := range added {
			lines[i] = pr.String()
		}
		return Change{}, added, errors.New("Nothing written: " + strings.Join(lines, "; "))
	}
	next.Problems = append(next.Problems, problems...)
	for _, problem := range p.state.Problems {
		if problem.File == oldPluginFolder {
			next.Problems = append(next.Problems, problem)
		}
	}
	if err := p.writeFileLocked(name, data); err != nil {
		return Change{}, nil, err
	}
	change := p.diffLocked(p.state, next, p.pluginSelections)
	p.digests = map[string]string{}
	for n, d := range candidate {
		p.digests[n] = digest(d)
	}
	p.state = next
	return change, nil, nil
}

func stateFromFiles(files map[string][]byte, opts Options, selections map[string]string) (State, []Problem) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	state, _, problems := loadSelectedFiles(names, func(name string) ([]byte, bool, error) { return files[name], true, nil }, opts, selections)
	return state, problems
}

func (p *Provider) hook(stage string) error {
	if p.failHook == nil {
		return nil
	}
	return p.failHook(stage)
}

// writeFileLocked writes a temporary file, syncs it, renames it into place
// and syncs the folder. Empty data deletes the file.
func (p *Provider) writeFileLocked(name string, data []byte) error {
	full := filepath.Join(p.root, filepath.FromSlash(name))
	dir := filepath.Dir(full)
	if err := project.MakePrivateDirectoryTree(dir); err != nil {
		return err
	}
	if len(data) == 0 {
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(dir)
	}
	tmp, err := project.CreatePrivateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := p.hook("before-sync"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := p.hook("before-rename"); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, full); err != nil {
		return err
	}
	if err := p.hook("after-rename"); err != nil {
		return err
	}
	return syncDir(dir)
}

// Entry is one row of `teamup config show`.
type Entry struct {
	Key       string
	Saved     any
	Running   any
	Default   any
	StartOnly bool
	Pending   bool // saved differs from running (a start-only key)
	Meaning   string
	// Display fields; see Key.
	Label, Group, Unit      string
	Minimum, Maximum, Never *int64
	// ShownWith is the boolean key that makes the entry matter ("" for none).
	ShownWith string
}

// Entries lists every setting with its saved and running value.
func (p *Provider) Entries() []Entry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return entries(p.state.Room, p.runningLocked(p.state).Room)
}

// EntriesOf lists every setting for a room with nothing running.
func EntriesOf(saved Room) []Entry { return entries(saved, saved) }

func entries(saved, running Room) []Entry {
	defaults := DefaultRoom()
	out := make([]Entry, 0, len(Keys))
	for _, key := range Keys {
		s, r := saved.Value(key.Name), running.Value(key.Name)
		out = append(out, Entry{Key: key.Name, Saved: s, Running: r, Default: defaults.Value(key.Name),
			StartOnly: key.StartOnly, Pending: jsonText(s) != jsonText(r), Meaning: key.Meaning,
			Label: key.Label, Group: key.Group, Unit: key.Unit, Minimum: key.Minimum, Maximum: key.Maximum, Never: key.Never, ShownWith: key.ShownWith})
	}
	return out
}

func CheckWithOptions(root string, opts Options) (State, []Problem) {
	selections, err := selectedPlugins(opts)
	if err != nil {
		return State{Room: DefaultRoom()}, []Problem{{File: "toolchain.json", Reason: err.Error()}}
	}
	state, _, problems := load(root, opts, selections)
	state.Problems = append(state.Problems, problems...)
	state.Problems = append(state.Problems, oldPluginFolderProblem(root)...)
	return state, problems
}
