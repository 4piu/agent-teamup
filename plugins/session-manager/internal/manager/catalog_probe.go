package manager

import (
	"context"
	"errors"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

type catalogProbeLifecycle interface {
	nativeControllerLifecycle
	ProcessID() int
}
type CodexCatalogProbe interface {
	catalogProbeLifecycle
	ListModels(context.Context) ([]codex.ModelOption, error)
	Preflight(context.Context, codex.PreflightOptions) (codex.PreflightObservation, error)
	ListThreads(context.Context, string, *string) (codex.ThreadListPage, error)
}
type OpenCodeCatalogProbe interface {
	catalogProbeLifecycle
	ListModels(context.Context) ([]managedopencode.ModelOption, error)
	ListSessions(context.Context, *string) (managedopencode.SessionListPage, error)
}

type CopilotCatalogProbe interface {
	catalogProbeLifecycle
	Initialize(context.Context) (acp.Capabilities, error)
	ListSessionPage(context.Context, string, *string) (acp.SessionPage, error)
}

// Named fields (not embedding) keep session-creating methods unreachable,
// including through a type assertion on a catalog value.
type codexCatalogProbe struct{ controller CodexController }

func (p *codexCatalogProbe) Close(ctx context.Context) error { return p.controller.Close(ctx) }
func (p *codexCatalogProbe) Done() <-chan struct{}           { return p.controller.Done() }
func (p *codexCatalogProbe) ProcessID() int {
	return p.controller.(interface{ ProcessID() int }).ProcessID()
}
func (p *codexCatalogProbe) ListModels(ctx context.Context) ([]codex.ModelOption, error) {
	return p.controller.ListModels(ctx)
}
func (p *codexCatalogProbe) Preflight(ctx context.Context, o codex.PreflightOptions) (codex.PreflightObservation, error) {
	return p.controller.Preflight(ctx, o)
}
func (p *codexCatalogProbe) ListThreads(ctx context.Context, cwd string, cursor *string) (codex.ThreadListPage, error) {
	return p.controller.ListThreads(ctx, cwd, cursor)
}

type openCodeCatalogProbe struct{ controller OpenCodeController }

func (p *openCodeCatalogProbe) Close(ctx context.Context) error { return p.controller.Close(ctx) }
func (p *openCodeCatalogProbe) Done() <-chan struct{}           { return p.controller.Done() }
func (p *openCodeCatalogProbe) ProcessID() int {
	return p.controller.(interface{ ProcessID() int }).ProcessID()
}
func (p *openCodeCatalogProbe) ListModels(ctx context.Context) ([]managedopencode.ModelOption, error) {
	return p.controller.ListModels(ctx)
}
func (p *openCodeCatalogProbe) ListSessions(ctx context.Context, cursor *string) (managedopencode.SessionListPage, error) {
	return p.controller.ListSessions(ctx, cursor)
}

// copilotProbeController is what a Copilot probe may call: no session is
// created, loaded or prompted through it.
type copilotProbeController interface {
	nativeControllerLifecycle
	Initialize(context.Context) (acp.Capabilities, error)
	ListSessionPage(context.Context, string, *string) (acp.SessionPage, error)
}

type copilotCatalogProbe struct{ controller copilotProbeController }

func (p *copilotCatalogProbe) Close(ctx context.Context) error { return p.controller.Close(ctx) }
func (p *copilotCatalogProbe) Done() <-chan struct{}           { return p.controller.Done() }
func (p *copilotCatalogProbe) ProcessID() int {
	return p.controller.(interface{ ProcessID() int }).ProcessID()
}
func (p *copilotCatalogProbe) Initialize(ctx context.Context) (acp.Capabilities, error) {
	return p.controller.Initialize(ctx)
}
func (p *copilotCatalogProbe) ListSessionPage(ctx context.Context, cwd string, cursor *string) (acp.SessionPage, error) {
	return p.controller.ListSessionPage(ctx, cwd, cursor)
}

func launchCatalogProbe[T catalogProbeLifecycle](ctx context.Context, m *NativeManager, profile config.Profile, launch func(context.Context, config.Profile) (T, error)) (controller T, finish func(), err error) {
	probe, err := m.store.BeginProbe(ctx, profile.Adapter)
	if err != nil {
		return controller, func() {}, err
	}
	// The hold is launch authority: without it the probe never starts.
	if holdErr := m.openHold(ctx, probeHoldID(probe.ID)); holdErr != nil {
		persist, cancel := persistenceContext(context.Background())
		_ = m.store.FinishProbeNotStarted(persist, probe.ID, notStartedBecause(holdErr))
		cancel()
		m.sweepQuietly()
		return controller, func() {}, holdErr
	}
	var observed bool
	var failureIdentity *nativeprocess.Identity
	var launchErr error
	finish = func() {
		defer m.sweepQuietly()
		persist, cancel := persistenceContext(context.Background())
		defer cancel()
		if !observed && nativeprocess.NeverStarted(launchErr) {
			_ = m.store.FinishProbeNotStarted(persist, probe.ID, launchErr)
			return
		}
		var absent = probe.ProcessEvidence
		if !observed {
			absent = failureIdentity
			if absent != nil {
				if gone, e := m.processObserver.Absent(*absent); e != nil || !gone {
					absent = nil
				}
			}
		} else {
			closeCtx, stop := boundedContext(context.Background(), releaseStepTimeout)
			closeErr := controller.Close(closeCtx)
			stop()
			if closeErr != nil || !channelClosed(controller.Done()) || absent == nil {
				absent = nil
			} else if gone, observeErr := m.processObserver.Absent(*absent); observeErr != nil || !gone {
				absent = nil
			}
		}
		_ = m.store.FinishProbe(persist, probe.ID, absent)
	}
	controller, err = launch(ctx, profile)
	launchErr = err
	// Native interfaces are nullable. No assertion or method is made on a
	// missing handle, including a launch that returned no handle with an error.
	if any(controller) == nil {
		if identity, ok := nativeprocess.FailedLaunchIdentity(err); ok {
			persist, cancel := persistenceContext(context.Background())
			if writeErr := m.store.RecordProbeProcess(persist, probe.ID, identity); writeErr == nil {
				failureIdentity = &identity
			} else {
				err = errors.Join(err, writeErr)
			}
			cancel()
		}
		return controller, finish, err
	}
	observed = true
	identity, captureErr := m.processObserver.Capture(controller.ProcessID())
	if captureErr == nil {
		persist, cancel := persistenceContext(ctx)
		captureErr = m.store.RecordProbeProcess(persist, probe.ID, identity)
		cancel()
		if captureErr == nil {
			probe.ProcessEvidence = &identity
		}
	}
	return controller, finish, errors.Join(err, captureErr)
}
