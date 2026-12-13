package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/projectbackup"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

func runBackup(ctx context.Context, args []string, getenv Environment, stdout, stderr io.Writer) int {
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
	selected, err := project.Discover(ctx, cwd)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		return ExitFailure
	}
	now := time.Now().UTC()
	if target != "" {
		if target, err = filepath.Abs(target); err != nil {
			fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
			return ExitFailure
		}
	}
	result, err := backupProject(ctx, selected.Root, selected.Binding.ProjectID, target, now)
	if err != nil {
		if writePendingTurnOnFileError(stderr, err) {
			return ExitFailure
		}
		if errors.Is(err, projectbackup.ErrAlreadyRunning) {
			_, _ = fmt.Fprintln(stderr, "teamup: backup: A backup is already running.")
		} else {
			_, _ = fmt.Fprintf(stderr, "teamup: backup: %v\n", err)
		}
		return ExitFailure
	}
	return writeBackupResult(stdout, result)
}

func writeBackupResult(stdout io.Writer, result projectbackup.Result) int {
	code := ExitOK
	if len(result.Missing) > 0 {
		fmt.Fprintf(stdout, "Backed up to %s, but %d attachment(s) were already missing from the room: %s.\n", result.Path, len(result.Missing), strings.Join(result.Missing, ", "))
		code = ExitFailure
	} else {
		fmt.Fprintf(stdout, "Backed up to %s.\n", result.Path)
	}
	if result.PreviousError != "" {
		fmt.Fprintln(stdout, result.PreviousError)
	} else if result.CopiedAttachments > 0 {
		fmt.Fprintf(stdout, "Copied %d attachment(s) in full because they couldn't be linked to the previous backup.\n", result.CopiedAttachments)
	}
	if len(result.Removed) > 0 {
		fmt.Fprintf(stdout, "Removed %d older backup(s) from %s.\n", len(result.Removed), filepath.Dir(result.Removed[0]))
	}
	for _, failure := range result.RemoveFailed {
		fmt.Fprintf(stdout, "Couldn't remove older backup %s: %s.\n", failure.Path, failure.Reason)
		code = ExitFailure
	}
	return code
}

func backupProject(ctx context.Context, root, projectID, target string, now time.Time) (projectbackup.Result, error) {
	status, err := runtimecore.Probe(ctx, root)
	if errors.Is(err, runtimecore.ErrNotRunning) {
		return projectbackup.Create(ctx, root, projectID, target, now)
	}
	if err != nil {
		return projectbackup.Result{}, fmt.Errorf("could not reach the project server: %w", err)
	}
	if err := applyLauncherTurnOns(ctx, status.SocketPath); err != nil {
		return projectbackup.Result{}, err
	}
	client := newChatAPIClient(status.SocketPath, chatIntentUse)
	defer client.close()
	session, err := client.bootstrap(ctx, false)
	if err != nil {
		return projectbackup.Result{}, err
	}
	defer func() {
		_, _, _ = client.request(context.Background(), http.MethodDelete, "/v1/session", nil, session.Handle, nil)
	}()
	body, err := json.Marshal(backupRequestBody(target))
	if err != nil {
		return projectbackup.Result{}, err
	}
	data, _, err := client.request(ctx, http.MethodPost, "/v1/backup", body, session.Handle, nil)
	if err != nil {
		return projectbackup.Result{}, err
	}
	var result projectbackup.Result
	if err := json.Unmarshal(data, &result); err != nil || result.Path == "" {
		return projectbackup.Result{}, errors.New("local API returned an invalid backup response")
	}
	return result, nil
}

func backupRequestBody(target string) map[string]string {
	if target == "" {
		return map[string]string{}
	}
	return map[string]string{"target": target}
}
