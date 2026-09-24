// Package project manages strict, local Teamup project bindings.
package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Project is one resolved Teamup project binding and its applicable scope.
type Project struct {
	Root        string
	BindingPath string
	Binding     Binding
}

// Discover finds the most-specific project binding applicable to start.
func Discover(ctx context.Context, start string) (Project, error) {
	_ = ctx
	directory, err := canonicalStartDirectory(start)
	if err != nil {
		return Project{}, &InvalidError{Path: start, Err: err}
	}

	for _, scope := range ancestors(directory) {
		bindingPath := filepath.Join(scope, ".teamup", "project.json")
		binding, found, err := readBindingIfExists(bindingPath)
		if err != nil {
			return Project{}, err
		}
		if found {
			return Project{
				Root:        scope,
				BindingPath: bindingPath,
				Binding:     binding,
			}, nil
		}
	}
	return Project{}, &NotFoundError{Start: directory}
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
