package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/destroy"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func runDestroy(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dryRun, yes := false, false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			if dryRun {
				return usageError(stderr, "--dry-run was specified more than once")
			}
			dryRun = true
		case "--yes":
			if yes {
				return usageError(stderr, "--yes was specified more than once")
			}
			yes = true
		default:
			return usageError(stderr, "usage: teamup delete [--dry-run|--yes]")
		}
	}
	if dryRun && yes {
		return usageError(stderr, "--dry-run and --yes cannot be combined")
	}
	ctx := context.Background()
	cwd, err := os.Getwd()
	if err != nil {
		return commandError(stderr, "resolve current directory", err)
	}
	selected, err := project.Discover(ctx, cwd)
	if err != nil {
		return commandError(stderr, "discover project", err)
	}
	plan, err := destroy.Preview(ctx, selected.Root)
	if err != nil {
		return commandError(stderr, "preview project destruction", err)
	}
	_, _ = fmt.Fprintf(stdout, "Project %s at %s\n", plan.ProjectID, plan.Root)
	for _, target := range plan.Targets {
		_, _ = fmt.Fprintf(stdout, "  %s %s (%s)\n", target.Action, target.Path, target.Kind)
	}
	for _, path := range plan.Retained {
		_, _ = fmt.Fprintf(stderr, "teamup: warning: %s is not Teamup state; destroy keeps it\n", path)
	}
	for _, path := range plan.RetainedLocks {
		_, _ = fmt.Fprintf(stderr, "teamup: warning: destroy keeps %s\n", path)
	}
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no processes stopped or files changed. Native harness conversations are preserved.")
		return ExitOK
	}
	_, _ = fmt.Fprintln(stdout, "This permanently deletes Teamup room history and project state. Native harness conversations are preserved.")
	if !yes {
		_, _ = fmt.Fprint(stdout, "Type yes to destroy this Teamup project: ")
		line, readErr := bufio.NewReader(stdin).ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return commandError(stderr, "read destruction confirmation", readErr)
		}
		if strings.TrimSpace(line) != "yes" {
			_, _ = fmt.Fprintln(stderr, "teamup: destruction cancelled; confirmation was not yes")
			return ExitOperationFailed
		}
	}
	var stop func(context.Context) error
	var stopErr error
	if plan.RequiresStop {
		stop = func(ctx context.Context) error {
			_, stopErr = runtimecore.Down(ctx, selected.Root, false)
			return stopErr
		}
	}
	if err := destroy.ExecuteWithStop(ctx, plan, stop); err != nil {
		if stopErr != nil {
			return commandError(stderr, "stop server before destruction", stopErr)
		}
		if errors.Is(err, destroy.ErrStateInUse) {
			_, _ = fmt.Fprintln(stderr, err)
			return ExitFailure
		}
		return commandError(stderr, "destroy project", err)
	}
	_, _ = fmt.Fprintln(stdout, "Teamup project destroyed. Native harness conversations were preserved.")
	if len(plan.Retained) > 0 {
		_, _ = fmt.Fprintf(stdout, "Kept unrecognized entries under %s (%d); remove them yourself when no longer needed.\n", filepath.Join(plan.Root, ".teamup"), len(plan.Retained))
	}
	return ExitOK
}
