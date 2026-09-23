// Package managedacp defines the fixed core-side room identities for managed
// structured-session candidates. Native lifecycle and protocol behavior remain in each
// session-manager adapter; this package only supplies chat presence and tools.
package managedacp

import (
	"context"
	"errors"
	"io"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
)

type Profile struct {
	Name             string
	DisplayName      string
	AdapterID        string
	AdapterVersion   string
	SubjectNamespace string
	PromptMethodID   string
	Methods          []copilot.ManagedMethod
	Description      string
}

var profiles = map[string]Profile{
	"cursor": {
		Name: "cursor", DisplayName: "Cursor", AdapterID: "teamup.cursor", AdapterVersion: "1",
		SubjectNamespace: "cursor/acp-session-v1", PromptMethodID: "cursor/execute-prompt",
		Description: "Cursor CLI managed ACP conversation",
	},
	"grok": {
		Name: "grok", DisplayName: "Grok Build", AdapterID: "teamup.grok-build", AdapterVersion: "1",
		SubjectNamespace: "grok-build/session-v1", PromptMethodID: "grok-build/execute-prompt",
		Description: "Grok Build managed ACP conversation",
	},
	"kimi": {
		Name: "kimi", DisplayName: "Kimi Code", AdapterID: "teamup.kimi-code", AdapterVersion: "1",
		SubjectNamespace: "kimi-code/session-v1", PromptMethodID: "kimi-code/execute-prompt",
		Description: "Kimi Code managed ACP conversation",
	},
	"qwen": {
		Name: "qwen", DisplayName: "Qwen Code", AdapterID: "teamup.qwen-code", AdapterVersion: "1",
		SubjectNamespace: "qwen-code/session-v1", PromptMethodID: "qwen-code/execute-prompt",
		Description: "Qwen Code managed ACP conversation",
	},
	"pi": {
		Name: "pi", DisplayName: "Pi", AdapterID: "teamup.pi", AdapterVersion: "1",
		SubjectNamespace: "pi/session-v1",
		Description:      "Pi managed RPC conversation",
		Methods: []copilot.ManagedMethod{
			{MethodID: "pi/follow-up", DisplayLabel: "Queue Pi follow-up", SuccessBoundary: "Pi accepted the message into its native follow-up queue.", ResponseKind: "queued"},
			{MethodID: "pi/steer-queued", DisplayLabel: "Queue Pi steering message", SuccessBoundary: "Pi accepted the message into its native steering queue; receiver execution is not yet claimed.", ResponseKind: "queued"},
		},
	},
}

func Lookup(name string) (Profile, bool) {
	profile, ok := profiles[name]
	return profile, ok
}

func RunManagedHold(ctx context.Context, input io.Reader, output io.Writer, name, sessionID string) error {
	profile, ok := Lookup(name)
	if !ok {
		return errors.New("managed ACP connector is not recognized")
	}
	chatProfile := connectorchat.Profile{
		AdapterID: profile.AdapterID, AdapterVersion: profile.AdapterVersion,
		SubjectNamespace: profile.SubjectNamespace, DisplayPrefix: profile.DisplayName,
		Description: profile.Description,
	}
	if len(profile.Methods) != 0 {
		return copilot.RunManagedHoldMethods(ctx, input, output, sessionID, chatProfile, profile.Methods)
	}
	return copilot.RunManagedHoldProfile(ctx, input, output, sessionID, chatProfile, profile.PromptMethodID)
}
