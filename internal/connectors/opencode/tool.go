package opencode

import (
	"context"
	"errors"
	"io"
	"regexp"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

var sessionIDPattern = regexp.MustCompile(`^ses_[A-Za-z0-9]{16,128}$`)

type room = connectorchat.ToolRoom
type roomFactory func(context.Context, string) (room, error)

func newLocalRoom(parent context.Context, subject string) (room, error) {
	return localroom.New(parent, localroom.Options{
		Profile: connectorchat.Profile{
			AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
			DisplayPrefix: "OpenCode", Description: "OpenCode project-plugin conversation",
		},
		Subject: subject, Methods: []localroom.MethodAdvertisement{},
		AvailabilityState: "available", WorkState: "unknown",
	})
}

// RunTool preserves compatibility with the first generated plugin by performing
// one bounded room operation for the exact session ID supplied by OpenCode's
// tool executor context. Current plugins use RunBridge for persistent presence.
func RunTool(ctx context.Context, input io.Reader, output io.Writer, sessionID, method string) error {
	return runTool(ctx, input, output, sessionID, method, newLocalRoom)
}

func runTool(ctx context.Context, input io.Reader, output io.Writer, sessionID, method string, factory roomFactory) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return errors.New("OpenCode session ID is invalid")
	}
	if !connectorchat.ValidOneCallMethod(method) {
		return errors.New("OpenCode Teamup tool method is invalid")
	}
	if factory == nil {
		return errors.New("OpenCode room factory is required")
	}
	return connectorchat.RunOneCall(ctx, input, output, method, func(ctx context.Context) (connectorchat.ToolRoom, error) {
		return factory(ctx, sessionID)
	})
}
