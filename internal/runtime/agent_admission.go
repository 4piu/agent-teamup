package runtime

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
)

// projectAgentBootstrapPolicy combines the independently configured BYOC
// allowlist and live, service-approved managed grants. Admission is serialized
// with enablement through ProjectRepository, including the session creation.
type projectAgentBootstrapPolicy struct {
	byoc    *httpapi.AgentBootstrapAllowlist
	plugins *plugins.ProjectRepository
}

func (policy projectAgentBootstrapPolicy) AuthorizeAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest) error {
	if policy.byoc.AuthorizeAgentBootstrap(ctx, request) == nil {
		return nil
	}
	return policy.plugins.AdmitAgentBootstrap(ctx, managedAdapterFromRequest(request), false, func() error { return nil })
}

func (policy projectAgentBootstrapPolicy) AdmitAgentBootstrap(ctx context.Context, request httpapi.AgentBootstrapRequest, issue func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	byocErr := policy.byoc.AuthorizeAgentBootstrap(ctx, request)
	if byocErr != nil && !errors.Is(byocErr, chat.ErrForbidden) {
		return chat.AgentAttachment{}, byocErr
	}
	var attachment chat.AgentAttachment
	err := policy.plugins.AdmitAgentBootstrap(ctx, managedAdapterFromRequest(request), byocErr == nil, func() error {
		var issueErr error
		attachment, issueErr = issue()
		return issueErr
	})
	return attachment, err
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

func isFixtureAdapter(request httpapi.AgentBootstrapRequest) bool {
	return request.AdapterID == "fixture.local" && request.AdapterVersion == "1" && request.SubjectNamespace == "fixture"
}
