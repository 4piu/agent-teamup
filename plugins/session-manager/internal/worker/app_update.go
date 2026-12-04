package worker

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// These observations are local to a recovery cycle. Only the last working
// version belongs in the store.
type startObservations struct {
	lastLogged       map[string]time.Time
	firstVersionRead bool
	warningRead      bool
	version          string
	recovered        bool
}

func (a *Actor) readAppVersion(ctx context.Context) string {
	if app, ok := a.app.(interface{ AppVersion(context.Context) string }); ok {
		return app.AppVersion(ctx)
	}
	return ""
}

func (a *Actor) recordSuccessfulStart(ctx context.Context, w *WorkerRecord) {
	if version := a.readAppVersion(ctx); version != "" {
		w.AppVersion = &version
	}
	if a.cycleSinceUS != nil {
		a.startObservations.recovered = true
	}
}

func (a *Actor) missingStartModelReason(ctx context.Context, model string) string {
	if model == "" {
		return ""
	}
	caps, err := a.capabilitiesForModel(ctx, model)
	if err == nil && len(caps.Models) > 0 && !slices.ContainsFunc(caps.Models, func(choice adapter.ModelChoice) bool {
		return choice.Model == model
	}) {
		return fmt.Sprintf("%s no longer offers the model %s. Change the model, then press Start.", a.options.AppName, model)
	}
	return ""
}

func (a *Actor) observeAppVersion(ctx context.Context, w WorkerRecord, warningDue bool) {
	observations := &a.startObservations
	if w.AppVersion == nil || observations.firstVersionRead && (!warningDue || observations.warningRead) {
		return
	}
	observations.firstVersionRead = true
	if warningDue {
		observations.warningRead = true
	}
	if version := a.readAppVersion(ctx); version != "" {
		observations.version = version
	}
}

func (a *Actor) changedAppVersion(w WorkerRecord) string {
	version := a.startObservations.version
	if w.AppVersion == nil || version == value(w.AppVersion) {
		return ""
	}
	return version
}

func (a *Actor) warnAppUpdate(ctx context.Context, w WorkerRecord, warning string) string {
	if warning == "" || !a.startObservations.firstVersionRead {
		return warning
	}
	a.observeAppVersion(ctx, w, true)
	if version := a.changedAppVersion(w); version != "" {
		return fmt.Sprintf("%s was updated from %s to %s. Teamup can't start it yet. Still trying.", a.options.AppName, value(w.AppVersion), version)
	}
	return warning
}

func (a *Actor) logNativeStartFailure(err error) {
	if class, ok := startFailureClass(a.app.Classify(err)); ok {
		a.logStartFailure(class, err)
	}
}

func (a *Actor) logStartFailure(class failureClass, err error) {
	if a.options.Log == nil {
		return
	}
	detail := "no error text"
	if err != nil && (class == folderMissing || err.Error() != "") {
		detail = err.Error()
	}
	now := a.options.Now()
	if last, ok := a.startObservations.lastLogged[detail]; ok && now.Sub(last) < 10*time.Minute {
		return
	}
	if a.startObservations.lastLogged == nil {
		a.startObservations.lastLogged = make(map[string]time.Time)
	}
	a.startObservations.lastLogged[detail] = now
	a.options.Log(fmt.Sprintf("worker %s: start failed: %s: %s", a.worker.MemberID, class, detail))
}
