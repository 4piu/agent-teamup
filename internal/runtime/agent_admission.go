package runtime

import (
	"context"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
)

// projectAgentBootstrapPolicy accepts local BYOC connector identities while
// reserving declared managed adapters for enabled server-owned services.
// Admission is serialized with enablement through ProjectRepository.
type projectAgentBootstrapPolicy struct {
	plugins *plugins.ProjectRepository
}

func (policy projectAgentBootstrapPolicy) AuthorizeAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest) error {
	if err := httpapi.ValidateAgentBootstrapIdentity(request); err != nil {
		return err
	}
	return policy.plugins.AdmitAgentBootstrap(ctx, managedAdapterFromRequest(request), func() error { return nil })
}

func (policy projectAgentBootstrapPolicy) AdmitAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest, issue func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	if err := httpapi.ValidateAgentBootstrapIdentity(request); err != nil {
		return chat.AgentAttachment{}, err
	}
	var attachment chat.AgentAttachment
	err := policy.plugins.AdmitAgentBootstrap(ctx, managedAdapterFromRequest(request), func() error {
		var issueErr error
		attachment, issueErr = issue()
		return issueErr
	})
	return attachment, err
}

func (policy projectAgentBootstrapPolicy) AdmitAgentEnrollment(ctx context.Context, request httpapi.AgentBootstrapRequest, enroll func() error) error {
	if err := httpapi.ValidateAgentBootstrapIdentity(request); err != nil {
		return err
	}
	return policy.plugins.AdmitAgentEnrollment(ctx, managedAdapterFromRequest(request), enroll)
}

func managedAdapterFromRequest(request httpapi.AgentBootstrapRequest) plugins.ManagedAdapter {
	return plugins.ManagedAdapter{
		AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion,
		SubjectNamespace: request.SubjectNamespace,
	}
}

type fixtureBootstrapPolicy struct {
	production httpapi.AgentBootstrapPolicy
}

func (policy fixtureBootstrapPolicy) AuthorizeAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest) error {
	if isFixtureAdapter(request) {
		return nil
	}
	return policy.production.AuthorizeAgentBootstrap(ctx, request)
}

func (policy fixtureBootstrapPolicy) AdmitAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest, issue func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	if isFixtureAdapter(request) {
		return issue()
	}
	return policy.production.AdmitAgentBootstrap(ctx, request, issue)
}

func (policy fixtureBootstrapPolicy) AdmitAgentEnrollment(ctx context.Context, request httpapi.AgentBootstrapRequest, enroll func() error) error {
	if isFixtureAdapter(request) {
		return enroll()
	}
	return policy.production.AdmitAgentEnrollment(ctx, request, enroll)
}

func isFixtureAdapter(request httpapi.AgentBootstrapRequest) bool {
	// The Claude tuple is for connector-only black-box tests launched with
	// TEAMUP_ENABLE_TEST_COMMANDS. It bypasses production managed-service
	// admission only in that explicit test server mode.
	return request.AdapterVersion == "1" && (request.AdapterID == "fixture.local" && request.SubjectNamespace == "fixture" ||
		request.AdapterID == "claude-stream-json" && request.SubjectNamespace == "claude-code-session-v1")
}
