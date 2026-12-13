package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func writePendingTurnOnFileError(stderr io.Writer, err error) bool {
	var journalErr *toolchain.PendingTurnOnFileError
	if !errors.As(err, &journalErr) {
		return false
	}
	_, _ = fmt.Fprintln(stderr, journalErr)
	return true
}

// ApplyPendingTurnOns uses the operator API without starting a room. The
// callback reports the start failure, if any, of each committed enablement.
func ApplyPendingTurnOns(ctx context.Context, root, socketPath string, report func(id, failure string)) error {
	pending, err := toolchain.PendingTurnOns(root)
	if err != nil {
		return &toolchain.PendingTurnOnFileError{Err: err}
	}
	if len(pending) == 0 {
		return nil
	}
	client := newChatAPIClient(socketPath, chatIntentUse)
	defer client.close()
	operator, err := client.bootstrap(ctx, false)
	if err != nil {
		return err
	}
	defer func() { _ = client.closeSession(context.Background(), operator) }()

	var problems []error
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		failure, applied, err := client.applyPendingTurnOn(ctx, operator, root, id, pending[id])
		if err != nil {
			problems = append(problems, err)
			continue
		}
		if applied && report != nil {
			report(id, failure)
		}
	}
	return errors.Join(problems...)
}

func (client *chatAPIClient) applyPendingTurnOn(ctx context.Context, operator chatSession, root, id string, record toolchain.PendingTurnOn) (string, bool, error) {
	pluginPath := "/v1/plugins/" + url.PathEscape(id)
	if record.ExpectedRevision == nil {
		revision, err := client.pluginEnablementRevision(ctx, operator, pluginPath)
		if err != nil {
			return "", false, err
		}
		next := record
		next.ExpectedRevision = &revision
		updated, err := toolchain.ChangePendingTurnOn(root, id, record, &next)
		if err != nil {
			return "", false, &toolchain.PendingTurnOnFileError{Err: err}
		}
		if !updated {
			return "", false, nil
		}
		record = next
	}
	output, err := client.enablePluginAtRevision(ctx, operator, pluginPath, *record.ExpectedRevision)
	var apiErr *cliAPIError
	stale := errors.As(err, &apiErr) && apiErr.Code == "revision_conflict"
	if err != nil && !stale {
		return "", false, err
	}
	if _, err := toolchain.ChangePendingTurnOn(root, id, record, nil); err != nil {
		return "", false, &toolchain.PendingTurnOnFileError{Err: err}
	}
	failure, _ := output["start_failure"].(string)
	return failure, !stale, nil
}

type launcherProjectContext struct{}

func applyLauncherTurnOns(ctx context.Context, socketPath string) error {
	root, _ := ctx.Value(launcherProjectContext{}).(string)
	if root == "" {
		return nil
	}
	return ApplyPendingTurnOns(ctx, root, socketPath, nil)
}
