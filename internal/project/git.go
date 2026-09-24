package project

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

type gitProject struct {
	worktreeTop string
	gitDir      string
	commonDir   string
}

func inspectGit(ctx context.Context, directory string) (*gitProject, error) {
	gitPath, err := exec.LookPath("git")
	if errors.Is(err, exec.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	insideCommand := exec.CommandContext(
		ctx,
		gitPath,
		"-C", directory,
		"rev-parse",
		"--is-inside-work-tree",
	)
	insideCommand.Env = append(insideCommand.Environ(), "LC_ALL=C")
	insideOutput, err := insideCommand.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && isNotGitRepository(exitErr.Stderr) {
			return nil, nil
		}
		return nil, gitCommandError("detect work tree", err)
	}
	switch strings.TrimSpace(string(insideOutput)) {
	case "false":
		return nil, nil
	case "true":
	default:
		return nil, fmt.Errorf("inspect git project: unexpected work-tree result %q", insideOutput)
	}

	command := exec.CommandContext(
		ctx,
		gitPath,
		"-C", directory,
		"rev-parse",
		"--path-format=absolute",
		"--show-toplevel",
		"--git-dir",
		"--git-common-dir",
	)
	command.Env = append(command.Environ(), "LC_ALL=C")
	output, err := command.Output()
	if err != nil {
		return nil, gitCommandError("resolve work tree", err)
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) != 3 || lines[0] == "" || lines[1] == "" || lines[2] == "" {
		return nil, fmt.Errorf("inspect git project: unexpected rev-parse output %q", output)
	}
	top, err := canonicalExistingDirectory(lines[0])
	if err != nil {
		return nil, err
	}
	gitDir, err := canonicalExistingDirectory(lines[1])
	if err != nil {
		return nil, err
	}
	common, err := canonicalExistingDirectory(lines[2])
	if err != nil {
		return nil, err
	}
	return &gitProject{worktreeTop: top, gitDir: gitDir, commonDir: common}, nil
}

func isNotGitRepository(stderr []byte) bool {
	message := strings.TrimSpace(string(stderr))
	return strings.HasPrefix(message, "fatal: not a git repository")
}

func gitCommandError(operation string, err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		stderr := strings.TrimSpace(string(exitErr.Stderr))
		if stderr != "" {
			return fmt.Errorf("inspect git project: %s: %w: %s", operation, err, stderr)
		}
	}
	return fmt.Errorf("inspect git project: %s: %w", operation, err)
}

// legacyGitBindingPath is used only to migrate bindings written before Teamup
// standardized on the project-local .teamup directory.
func legacyGitBindingPath(project *gitProject) string {
	return filepath.Join(project.commonDir, "teamup", "project.json")
}

func (project *gitProject) isPrimaryWorktree() bool {
	return project.gitDir == project.commonDir
}
