// Package amp implements the pinned Amp project-plugin connector profile.
package amp

import (
	"context"
	"io"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
)

const (
	AdapterID        = "teamup.amp"
	AdapterVersion   = "1"
	SubjectNamespace = "amp/thread-v1"
	PinnedVersion    = "0.0.1790152370-gb14497"
)

var threadIDPattern = regexp.MustCompile(`^T-[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

var deliveryMethods = []copilot.ManagedMethod{
	{MethodID: "amp/append-message", DisplayLabel: "Queue Amp message", SuccessBoundary: "Amp accepted the message into the exact thread.", ResponseKind: "queued"},
	{MethodID: "amp/steer-queued", DisplayLabel: "Prefer Amp steering message", SuccessBoundary: "Amp accepted the message with native steer preference; receiver execution is not yet claimed.", ResponseKind: "queued"},
}

func ValidThreadID(value string) bool { return threadIDPattern.MatchString(value) }

func RunHold(ctx context.Context, input io.Reader, output io.Writer, threadID string) error {
	return copilot.RunManagedHoldSubject(ctx, input, output, threadID, connectorchat.Profile{
		AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Amp", Description: "Amp project-plugin thread",
	}, deliveryMethods, ValidThreadID)
}
