package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

var errModelConfirmation error = plainError("The app didn't confirm the change.")

// ValidateModel is also used at Create admission. No native settings write is
// allowed until the fresh capability list has validated the complete pair.
func ValidateModel(c adapter.Capabilities, app, model string, effort *string) error {
	for _, m := range c.Models {
		if m.Model != model {
			continue
		}
		if len(m.Efforts) == 0 {
			if effort != nil {
				return errors.New("This model has no effort levels.")
			}
			return nil
		}
		if effort != nil {
			for _, level := range m.Efforts {
				if *effort == level {
					return nil
				}
			}
		}
		return errors.New("Choose an effort level for this model.")
	}
	return &UnofferedModelError{App: app, Model: model}
}

// UnofferedModelError identifies the model-list refusal separately from an
// effort error: Create fails before reserve so the room dismisses its member.
type UnofferedModelError struct{ App, Model string }

func (e *UnofferedModelError) Error() string {
	return fmt.Sprintf("%s doesn't offer the model %s. Choose one of the models it lists.", e.App, e.Model)
}

func (a *Actor) modelStep(ctx context.Context, step string, w WorkerRecord, args json.RawMessage) (string, *string, error) {
	if a.options.ModelStep != nil {
		return a.options.ModelStep(ctx, step, w, args)
	}
	var request struct {
		Model  string  `json:"model"`
		Effort *string `json:"effort"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return "", nil, err
	}
	if a.modelDeadline.IsZero() {
		a.modelDeadline = a.options.Now().Add(30 * time.Second)
	}
	bound, cancel := context.WithDeadline(ctx, a.modelDeadline)
	defer cancel()
	if step == "set_model" {
		if err := a.app.SetModel(bound, a.subject(), request.Model, request.Effort); err != nil {
			// Claude has started its own turn: this error guarantees that no
			// settings write occurred, so there is nothing to undo.
			if errors.Is(err, claude.ErrNotIdle) {
				return "", nil, err
			}
			return "", nil, errModelConfirmation
		}
		return "", nil, nil
	}
	for {
		model, effort, err := a.app.ReadModel(bound, a.subject())
		if err == nil && model == request.Model && equalEffort(effort, request.Effort) {
			a.modelDeadline = time.Time{}
			return model, effort, nil
		}
		if err = bound.Err(); err != nil {
			return "", nil, errModelConfirmation
		}
		if err = a.options.Wait(bound, 100*time.Millisecond); err != nil {
			return "", nil, errModelConfirmation
		}
	}
}

func (a *Actor) saveStoredModel(ctx context.Context, c teamup.HostCommand, model string, effort *string) error {
	w := cloneWorker(a.worker)
	w.Model, w.Effort = &model, effort
	w.UpdatedAtUS = a.options.Now().UTC().UnixMicro()
	if w.State == "limited" {
		w.ResumesAtUS = &w.UpdatedAtUS
	}
	o := outcomeRecord{CommandID: c.ID, MemberID: c.MemberID, Outcome: "done", RecordedAtUS: w.UpdatedAtUS}
	if err := a.store.finish(ctx, &w, operationRecord{MemberID: c.MemberID, CommandID: c.ID}, o, false); err != nil {
		return err
	}
	a.worker = w
	a.report(ctx)
	a.reportOutcome(ctx, o)
	if w.State == "limited" {
		return a.resumeAfterModelChange(ctx)
	}
	return nil
}

// Run Try now's resume before another queued command is admitted.
func (a *Actor) resumeAfterModelChange(ctx context.Context) error {
	if err := a.resumeLimited(ctx); err != nil && !errors.Is(err, errLimitRetry) {
		return err
	}
	return nil
}

// SignedOutMessage tells the person how to make an app available again.
func SignedOutMessage(app string) string {
	return fmt.Sprintf("%s isn't signed in. Sign in to %s, then try again.", app, app)
}

// ModelReadRefusal describes a failed model read during a worker command.
func ModelReadRefusal(app string, err error) string {
	if errors.Is(err, adapter.ErrSignedOut) {
		return SignedOutMessage(app)
	}
	return fmt.Sprintf("%s isn't available because its models couldn't be read.", app)
}
