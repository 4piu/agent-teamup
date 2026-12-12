package configprovider

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
)

// LoadPlugin loads the selected bundle's own file before its first launch.
// Other files, their applied values and their problem lines stay unchanged.
// Loads share the write/reload locks and notify once when applied state changes.
func (p *Provider) LoadPlugin(id string, force bool) Result {
	p.nmu.Lock()
	defer p.nmu.Unlock()
	p.mu.Lock()
	if !validID(id) || p.opts.PluginSelections == nil {
		p.mu.Unlock()
		return Result{}
	}
	selections, err := p.opts.PluginSelections()
	if err != nil {
		revision := p.state.Revision
		p.mu.Unlock()
		return Result{Revision: revision, Problems: []Problem{{File: "toolchain.json", Reason: err.Error()}}}
	}
	selection, exists := selections[id]
	if !exists || !force && p.pluginSelections[id] == selection {
		revision := p.state.Revision
		p.mu.Unlock()
		return Result{Revision: revision}
	}
	name := PluginFile(id)
	loaded, digests, problems := loadSelectedFiles([]string{name}, func(file string) ([]byte, bool, error) { return readChecked(p.root, file) }, p.opts, selections)
	next := p.state
	next.files = maps.Clone(p.state.files)
	next.Plugins = maps.Clone(p.state.Plugins)
	next.HostProblems = maps.Clone(p.state.HostProblems)
	next.unloadedFiles = maps.Clone(p.state.unloadedFiles)
	next.Problems = nil
	for _, problem := range p.state.Problems {
		if problem.File != name && problem.File != id {
			next.Problems = append(next.Problems, problem)
		}
	}
	for _, problem := range loaded.Problems {
		if problem.File == name || problem.File == id {
			next.Problems = append(next.Problems, problem)
		}
	}
	next.Problems = append(next.Problems, problems...)
	delete(next.Plugins, id)
	delete(next.files, name)
	delete(next.HostProblems, id)
	delete(next.unloadedFiles, name)
	if data, ok := loaded.files[name]; ok {
		next.files[name] = data
	}
	if data, ok := loaded.Plugins[id]; ok {
		next.Plugins[id] = data
	}
	if problem, ok := loaded.HostProblems[id]; ok {
		next.HostProblems[id] = problem
	}
	if loaded.unloadedFiles[name] {
		next.unloadedFiles[name] = true
	}
	next.Revision = Revision(next.files)
	change := Change{Revision: next.Revision, Sections: []string{"plugins/" + id}, Lines: []string{fmt.Sprintf("%s: loaded", name)}, PluginLoad: true}
	for _, problem := range next.Problems {
		if problem.File == name || problem.File == id {
			change.Lines = append(change.Lines, problem.String())
		}
	}
	p.digests = maps.Clone(p.digests)
	delete(p.digests, name)
	if value, ok := digests[name]; ok {
		p.digests[name] = value
	}
	p.pluginSelections = maps.Clone(p.pluginSelections)
	p.pluginSelections[id] = selection
	unchanged := next.Revision == p.state.Revision &&
		bytes.Equal(next.Plugins[id], p.state.Plugins[id]) &&
		next.HostProblems[id] == p.state.HostProblems[id] &&
		next.unloadedFiles[name] == p.state.unloadedFiles[name] &&
		slices.Equal(pluginProblems(next.Problems, name, id), pluginProblems(p.state.Problems, name, id))
	p.state = next
	if unchanged {
		p.mu.Unlock()
		return Result{Revision: next.Revision}
	}
	saved, running := p.state, p.runningLocked(p.state)
	p.mu.Unlock()
	p.notify(change, saved, running)
	return Result{Applied: true, Change: change, Revision: next.Revision, Problems: problems}
}

func pluginProblems(problems []Problem, name, id string) []Problem {
	var own []Problem
	for _, problem := range problems {
		if problem.File == name || problem.File == id {
			own = append(own, problem)
		}
	}
	return own
}
