package hold

import (
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func TestManagedHoldAcceptsEmptyDescription(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	profile := connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "Fixture"}
	err := runManagedHoldSubject(ctx, strings.NewReader(""), &strings.Builder{}, "subject-1", profile, nil, func(string) bool { return true }, "", false)
	if err != nil && strings.Contains(err.Error(), "profile is incomplete") {
		t.Fatalf("empty description refused: %v", err)
	}
}
