package codexdriver

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

// The controller owns these plugin-local DTOs so ingress normalization and
// byte admission do not depend on the driver or a core implementation package.
type RuntimeObservation = codex.RuntimeObservation

type runtimeReader interface {
	RuntimeObservation(context.Context, string) (codex.RuntimeObservation, error)
}
