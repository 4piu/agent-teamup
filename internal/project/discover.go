// Package project manages strict, local Teamup project bindings.
package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Kind describes where the selected project binding is stored.
type Kind string

const (
	KindFilesystem Kind = "filesystem"
	KindGit        Kind = "git"
)

// Project is one resolved Teamup project binding and its applicable scope.
type Project struct {
	Root        string
	BindingPath string
	Binding     Binding
	Kind        Kind
}

type candidate struct {
	path string
	kind Kind
}

// Discover finds the most-specific project binding applicable to start.
func Discover(ctx context.Context, start string) (Project, error) {
	directory, err := canonicalStartDirectory(start)
	if err != nil {
		return Project{}, &InvalidError{Path: start, Err: err}
	}
	git, err := inspectGit(ctx, directory)
	if err != nil {
		return Project{}, &InvalidError{Path: directory, Err: err}
	}

	for _, scope := range ancestors(directory) {
		candidates := []candidate{{
			path: filepath.Join(scope, ".teamup", "project.json"),
			kind: KindFilesystem,
		}}
		if git != nil && scope == git.worktreeTop {
			candidates = append(candidates, candidate{
				path: gitBindingPath(git),
				kind: KindGit,
			})
		}

		project, found, err := resolveScope(scope, candidates)
		if err != nil {
			return Project{}, err
		}
		if found {
			return project, nil
		}
	}
	return Project{}, &NotFoundError{Start: directory}
}

func resolveScope(root string, candidates []candidate) (Project, bool, error) {
	var selected *Project
	for _, item := range candidates {
		binding, exists, err := readBindingIfExists(item.path)
		if err != nil {
			return Project{}, false, err
		}
		if !exists {
			continue
		}
		current := Project{
			Root:        root,
			BindingPath: item.path,
			Binding:     binding,
			Kind:        item.kind,
		}
		if selected == nil {
			selected = &current
			continue
		}
		if selected.Binding.ProjectID != current.Binding.ProjectID {
			return Project{}, false, &ConflictError{
				Root:       root,
				FirstPath:  selected.BindingPath,
				FirstID:    selected.Binding.ProjectID,
				SecondPath: current.BindingPath,
				SecondID:   current.Binding.ProjectID,
			}
		}
		// Prefer the Git-common binding as the canonical location when equal-scope
		// filesystem and Git bindings deliberately contain the same identity.
		if current.Kind == KindGit {
			selected = &current
		}
	}
	if selected == nil {
		return Project{}, false, nil
	}
	return *selected, true, nil
}

func canonicalStartDirectory(start string) (string, error) {
	if start == "" {
		return "", errors.New("empty start path")
	}
	absolute, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		resolved = filepath.Dir(resolved)
	}
	return filepath.Clean(resolved), nil
}

func canonicalExistingDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory")
	}
	return filepath.Clean(resolved), nil
}

func ancestors(start string) []string {
	var result []string
	for current := start; ; current = filepath.Dir(current) {
		result = append(result, current)
		parent := filepath.Dir(current)
		if parent == current {
			return result
		}
	}
}
