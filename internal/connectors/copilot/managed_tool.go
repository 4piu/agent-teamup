package copilot

import (
	"context"
	"errors"
	"io"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// RunManagedTool performs one bounded pull-on-call room operation for the
// exact ACP session ID supplied by the session manager's binding-scoped HTTP
// bridge. The model never supplies the native identity.
func RunManagedTool(ctx context.Context, input io.Reader, output io.Writer, sessionID, method string) error {
	canonical, err := canonicalSessionID(sessionID)
	if err != nil || canonical != sessionID {
		return errors.New("Copilot ACP session ID is invalid")
	}
	if !connectorchat.ValidOneCallMethod(method) {
		return errors.New("Copilot managed Teamup tool method is invalid")
	}
	return connectorchat.RunOneCall(ctx, input, output, method, func(parent context.Context) (connectorchat.ToolRoom, error) {
		return localroom.New(parent, localroom.Options{
			Profile: connectorchat.Profile{
				AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
				DisplayPrefix: "Copilot", Description: "GitHub Copilot CLI managed ACP conversation",
			},
			Subject: sessionID, Methods: []localroom.MethodAdvertisement{},
			AvailabilityState: "available", WorkState: "unknown",
		})
	})
}
