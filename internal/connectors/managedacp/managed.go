// Package managedacp defines the fixed core-side room identities for managed
// structured-session candidates. Native lifecycle and protocol behavior remain in each
// session-manager adapter; this package only supplies chat presence and tools.
package managedacp

import (
	"context"
	"errors"
	"io"

	"github.com/google/uuid"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/hold"
)

type Profile struct {
	Name             string
	DisplayName      string
	AdapterID        string
	AdapterVersion   string
	SubjectNamespace string
	PromptMethodID   string
	Methods          []hold.ManagedMethod
	Description      string
}

var profiles = map[string]Profile{
	"cursor": {
		Name: "cursor", DisplayName: "Cursor", AdapterID: "teamup.cursor", AdapterVersion: "1",
		SubjectNamespace: "cursor", PromptMethodID: "cursor/execute-prompt",
		Description: "Cursor CLI managed ACP conversation",
	},
	"grok": {
		Name: "grok", DisplayName: "Grok Build", AdapterID: "teamup.grok-build", AdapterVersion: "1",
		SubjectNamespace: "grok", PromptMethodID: "grok-build/execute-prompt",
		Description: "Grok Build managed ACP conversation",
	},
	"kimi": {
		Name: "kimi", DisplayName: "Kimi Code", AdapterID: "teamup.kimi-code", AdapterVersion: "1",
		SubjectNamespace: "kimi", PromptMethodID: "kimi-code/execute-prompt",
		Description: "Kimi Code managed ACP conversation",
	},
	"qwen": {
		Name: "qwen", DisplayName: "Qwen Code", AdapterID: "teamup.qwen-code", AdapterVersion: "1",
		SubjectNamespace: "qwen", PromptMethodID: "qwen-code/execute-prompt",
		Description: "Qwen Code managed ACP conversation",
	},
	"pi": {
		Name: "pi", DisplayName: "Pi", AdapterID: "teamup.pi", AdapterVersion: "1",
		SubjectNamespace: "pi",
		Description:      "Pi extension conversation",
		Methods: []hold.ManagedMethod{
			{MethodID: "pi/start-wake", DisplayLabel: "Wake idle Pi", SuccessBoundary: "The extension handed a content-free wake-up to Pi; no message read or native acceptance is claimed.", ResponseKind: "queued", NativeAction: "start"},
			{MethodID: "pi/follow-up", DisplayLabel: "Queue Pi wake-up", SuccessBoundary: "The extension handed a content-free follow-up wake-up to Pi; no message read or native acceptance is claimed.", ResponseKind: "queued", NativeAction: "queue"},
			{MethodID: "pi/steer-queued", DisplayLabel: "Prefer Pi steering wake-up", SuccessBoundary: "The extension handed a content-free steering wake-up to Pi; no message read or native acceptance is claimed.", ResponseKind: "queued", NativeAction: "steer"},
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
	if name == "pi" {
		// Decision: opt the extension into best-effort BYOC waking, including
		// idle start. Serves: unread mail can prompt an idle Pi to read its inbox.
		// Evidence: Pi 1.1.0 sendUserMessage dispatches idle input to prompt and
		// streaming input to follow-up/steer (the model-free source probe pins it).
		// Alternative: RPC follow_up alone only queues, and pull-only never wakes.
		// Cost: the void extension API proves no acceptance; a lost wake needs a
		// later trigger or reminder. The stream reply is not a mailbox receipt.
		return hold.RunPinnedHoldSubject(ctx, input, output, sessionID, chatProfile, profile.Methods, func(value string) bool {
			parsed, err := uuid.Parse(value)
			return err == nil && parsed.String() == value
		}, "")
	}
	if len(profile.Methods) != 0 {
		return hold.RunManagedHoldMethods(ctx, input, output, sessionID, chatProfile, profile.Methods)
	}
	return hold.RunManagedHoldProfile(ctx, input, output, sessionID, chatProfile, profile.PromptMethodID)
}
