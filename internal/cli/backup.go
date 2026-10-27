package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/projectbackup"
)

func runBackup(args []string, getenv Environment, stdout, stderr io.Writer) int {
	var target string
	switch {
	case len(args) == 0:
	case len(args) == 2 && args[0] == "--to" && strings.TrimSpace(args[1]) != "":
		target = args[1]
	default:
		return usageError(stderr, "usage: teamup backup [--to <dir>]")
	}
	cwd, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		return ExitFailure
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		return ExitFailure
	}
	now := time.Now().UTC()
	if target == "" {
		home := ""
		if getenv != nil {
			home = getenv("HOME")
		}
		if home == "" {
			home, err = os.UserHomeDir()
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
				return ExitFailure
			}
		}
		target = filepath.Join(home, ".local", "share", "teamup", "backups", selected.Binding.ProjectID, now.Format("20060102T150405.000Z"))
	} else if target, err = filepath.Abs(target); err != nil {
		_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		return ExitFailure
	}
	result, err := projectbackup.Create(context.Background(), selected.Root, selected.Binding.ProjectID, target, now)
	if err != nil {
		if errors.Is(err, projectbackup.ErrAlreadyRunning) {
			_, _ = fmt.Fprintln(stderr, "teamup: backup: A backup is already running.")
		} else {
			_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		}
		return ExitFailure
	}
	if len(result.Missing) > 0 {
		_, _ = fmt.Fprintf(stdout, "Backed up to %s, but %d attachment(s) were already missing from the room: %s.\n", result.Path, len(result.Missing), strings.Join(result.Missing, ", "))
		return ExitUsage
	}
	_, _ = fmt.Fprintf(stdout, "Backed up to %s.\n", result.Path)
	return ExitOK
}
