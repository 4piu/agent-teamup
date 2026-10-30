package copilot

import (
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

const bridgeSetupTimeout = 20 * time.Second

func copilotBYOCProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion,
		SubjectNamespace: SubjectNamespace, DisplayPrefix: "Copilot", DisplayName: "Copilot worker", Description: "GitHub Copilot CLI BYOC conversation"}
}

func copilotEnrollmentHint(err error) error {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this Copilot conversation has not joined Teamup; call teamup_join with a caller-chosen idempotency_key (reinstall the extension if that tool is missing): %w", err)
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s: %w", connectorchat.DismissedMembershipHint, err)
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this conversation is service-managed; BYOC cannot take it over: %w", err)
	default:
		return err
	}
}

func managedCopilotProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: "copilot-acp", AdapterVersion: "1", SubjectNamespace: "copilot", DisplayPrefix: "Copilot", Description: "Managed Copilot conversation"}
}
