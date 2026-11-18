// Package amp implements the pinned Amp project-plugin connector profile.
package amp

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/hold"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
)

const (
	AdapterID        = "teamup.amp"
	AdapterVersion   = "1"
	SubjectNamespace = "amp"
	PinnedVersion    = "0.0.1790152370-gb14497"
)

var threadIDPattern = regexp.MustCompile(`^T-[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var deliveryMethods = []hold.ManagedMethod{
	{MethodID: "amp/append-message", DisplayLabel: "Queue Amp message", SuccessBoundary: "Amp accepted the message into the exact thread.", ResponseKind: "queued", NativeAction: "queue"},
	{MethodID: "amp/steer-queued", DisplayLabel: "Prefer Amp steering message", SuccessBoundary: "Amp accepted the message with native steer preference; receiver execution is not yet claimed.", ResponseKind: "queued", NativeAction: "steer"},
}

func ValidThreadID(value string) bool { return threadIDPattern.MatchString(value) }

func RunHold(ctx context.Context, input io.Reader, output io.Writer, threadID, expectedRoomID string) error {
	if !ValidThreadID(threadID) {
		return fmt.Errorf("Amp thread ID is invalid")
	}
	if err := identity.Validate(expectedRoomID, "prj"); err != nil {
		return fmt.Errorf("Amp expected room ID is invalid: %w", err)
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve Amp working directory: %w", err)
	}
	if err := verifyAmpRoomIntent(ctx, workingDirectory, expectedRoomID); err != nil {
		return err
	}
	return hold.RunPinnedHoldSubject(ctx, input, output, threadID, ampProfile(), deliveryMethods, ValidThreadID, expectedRoomID)
}

func verifyAmpRoomIntent(ctx context.Context, workingDirectory, expectedRoomID string) error {
	selected, err := project.Discover(ctx, workingDirectory)
	if err != nil {
		return fmt.Errorf("discover Amp Teamup room: %w", err)
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("Amp connector belongs to Teamup room %s, but this directory resolves to %s; reinstall the connector here", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}

func ampProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace, DisplayPrefix: "Amp"}
}
