package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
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
			return usageError(stderr, "usage: teamup destroy [--dry-run|--yes]")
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
	if dryRun {
		_, _ = fmt.Fprintln(stdout, "Dry run only; no processes stopped or files changed. Native harness conversations are preserved.")
		return ExitOK
	}
	_, _ = fmt.Fprintln(stdout, "This permanently deletes Teamup room history and project state. Native harness conversations are preserved.")
	if !yes {
		_, _ = fmt.Fprintf(stdout, "Type project ID %s to confirm: ", plan.ProjectID)
		line, readErr := bufio.NewReader(stdin).ReadString('\n')
		if readErr != nil && readErr != io.EOF {
			return commandError(stderr, "read destruction confirmation", readErr)
		}
		if strings.TrimSpace(line) != plan.ProjectID {
			_, _ = fmt.Fprintln(stderr, "teamup: destruction cancelled; project ID did not match")
			return ExitOperationFailed
		}
	}
	if plan.RequiresStop {
		if _, err := runtimecore.Down(ctx, selected.Root, false); err != nil {
			return commandError(stderr, "stop server before destruction", err)
		}
	}
	if err := destroy.Execute(ctx, plan); err != nil {
		return commandError(stderr, "destroy project", err)
	}
	_, _ = fmt.Fprintln(stdout, "Teamup project destroyed. Native harness conversations were preserved.")
	return ExitOK
}
