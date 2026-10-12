package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// ServiceControl is one unconsumed control the core lists for this service:
// a member dismissal's remove (target_kind binding) or an abandon of one
// exact command (target_kind operation). An operation target's binding and
// member are captured facts and may be null; nothing is inferred from them.
type ServiceControl struct {
	ControlID           string          `json:"control_id"`
	TargetKind          string          `json:"target_kind"`
	BindingID           string          `json:"binding_id"`
	MemberID            string          `json:"member_id"`
	MemberEpochCaptured int64           `json:"member_epoch_captured"`
	Kind                string          `json:"kind"`
	Options             json.RawMessage `json:"options"`
	DismissalID         string          `json:"dismissal_id"`
	CreatedAt           string          `json:"created_at"`
	// Operation targets only: the exact command and its core effect epoch
	// before and after the abandon's cutoff.
	TargetCommandID     string `json:"target_command_id"`
	EffectEpochCaptured int64  `json:"effect_epoch_captured"`
	EffectEpochAfter    int64  `json:"effect_epoch_after"`
}

// validServiceControl checks one listed control's target shape.
func validServiceControl(control ServiceControl) bool {
	if control.ControlID == "" || !json.Valid(control.Options) {
		return false
	}
	switch {
	case control.TargetKind == "binding" && control.Kind == "remove":
		return control.BindingID != ""
	case control.TargetKind == "operation" && control.Kind == "abandon":
		return control.TargetCommandID != "" && control.EffectEpochCaptured >= 1 && control.EffectEpochAfter > control.EffectEpochCaptured
	}
	return false
}

// ObligationHandover names the local obligation and the open successor hold
// that take over a consumed control, or a cancel's admitted cleanup.
type ObligationHandover struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	HoldID   string `json:"hold_id"`
}

// CancelRecord is a worker.cancel's durable local decision, applied to the
// target spawn by the core's record-cancel finalizer. Obligation is nil for
// not_applicable.
type CancelRecord struct {
	TargetCommandID   string
	CancelCommandID   string
	Decision          string
	TargetEffectEpoch int64
	Obligation        *ObligationHandover
}

// BindingRetirement is the core's answer to a binding retirement. The owner
// is the linked member's current exact control owner, not a frozen receipt.
type BindingRetirement struct {
	// MemberID is the binding's linked member, or empty when unlinked.
	MemberID     string
	ControlOwner *ControlOwner
}

// RemovalNativeSession is the native conversation part of a removal result.
type RemovalNativeSession struct {
	State            string  `json:"state"`
	SubjectNamespace *string `json:"subject_namespace"`
	SubjectValue     *string `json:"subject_value"`
}

// RemovalCreators summarizes creator accounting; per-creator detail stays in
// the manager's records.
type RemovalCreators struct {
	State string `json:"state"`
	Count int    `json:"count"`
}

// RemovalResult is the final, bounded cleanup summary a control reports.
type RemovalResult struct {
	ControllerProcess string               `json:"controller_process"`
	NativeSession     RemovalNativeSession `json:"native_session"`
	Deletion          string               `json:"deletion"`
	Creators          RemovalCreators      `json:"creators"`
}

const serviceControlPageLimit = 100

// ListServiceControls reads one page of this service's unconsumed controls.
// next is empty on the last page; a traversal then restarts without after.
func (client *Client) ListServiceControls(ctx context.Context, after string) ([]ServiceControl, string, error) {
	query := url.Values{"limit": {fmt.Sprint(serviceControlPageLimit)}}
	if after != "" {
		query.Set("after", after)
	}
	var page struct {
		Controls  []ServiceControl `json:"controls"`
		NextAfter *string          `json:"next_after"`
	}
	if err := client.request(ctx, http.MethodGet, "/v1/service-controls?"+query.Encode(), nil, http.StatusOK, &page); err != nil {
		return nil, "", err
	}
	if page.Controls == nil {
		return nil, "", errors.New("Teamup returned no service control list")
	}
	previous := after
	for _, control := range page.Controls {
		if !validServiceControl(control) || control.ControlID <= previous {
			return nil, "", errors.New("Teamup returned an invalid or unordered service control")
		}
		previous = control.ControlID
	}
	next := ""
	if page.NextAfter != nil {
		if len(page.Controls) == 0 || *page.NextAfter != page.Controls[len(page.Controls)-1].ControlID {
			return nil, "", errors.New("Teamup returned an inconsistent service control cursor")
		}
		next = *page.NextAfter
	}
	return page.Controls, next, nil
}

// ConsumeServiceControl hands a control over to this manager's durable
// obligation: the exact obligation, revision and open successor hold. The
// core checks the hold is open and this service's on first consume; an
// exact replay returns the original consumption, even after the hold was
// released, and a changed tuple conflicts.
func (client *Client) ConsumeServiceControl(ctx context.Context, controlID string, handover ObligationHandover) error {
	body, err := json.Marshal(map[string]any{"obligation_id": handover.ID, "obligation_revision": handover.Revision, "hold_id": handover.HoldID})
	if err != nil {
		return err
	}
	var result struct {
		ControlID string `json:"control_id"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/service-controls/"+url.PathEscape(controlID)+":consume", body, http.StatusOK, &result); err != nil {
		return err
	}
	if result.ControlID != controlID {
		return errors.New("Teamup consumed a different service control")
	}
	return nil
}

// RetireServiceBinding commits the core-side removal fence for a binding:
// later claims, registrations and managed attaches are refused.
func (client *Client) RetireServiceBinding(ctx context.Context, bindingID string) (BindingRetirement, error) {
	var result struct {
		Binding struct {
			BindingID        string  `json:"binding_id"`
			MemberID         *string `json:"member_id"`
			RetiredAt        string  `json:"retired_at"`
			RetirementReason string  `json:"retirement_reason"`
		} `json:"binding"`
		ControlOwner *ControlOwner `json:"control_owner"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/service-bindings/"+url.PathEscape(bindingID)+":retire", nil, http.StatusOK, &result); err != nil {
		return BindingRetirement{}, err
	}
	if result.Binding.BindingID != bindingID || result.Binding.RetiredAt == "" || result.Binding.RetirementReason != "remove" {
		return BindingRetirement{}, errors.New("Teamup returned an invalid binding retirement")
	}
	retirement := BindingRetirement{ControlOwner: result.ControlOwner}
	if result.Binding.MemberID != nil {
		retirement.MemberID = *result.Binding.MemberID
	}
	if retirement.ControlOwner != nil && retirement.MemberID == "" {
		return BindingRetirement{}, errors.New("Teamup returned a control owner for an unlinked binding")
	}
	return retirement, nil
}

// ReportServiceControlResult reports a control's final summary once. An
// identical replay succeeds; a different result is a recorded conflict.
func (client *Client) ReportServiceControlResult(ctx context.Context, controlID string, removal RemovalResult) error {
	body, err := json.Marshal(removal)
	if err != nil {
		return err
	}
	var result struct {
		ControlID string `json:"control_id"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/service-controls/"+url.PathEscape(controlID)+":report-result", body, http.StatusOK, &result); err != nil {
		return err
	}
	if result.ControlID != controlID {
		return errors.New("Teamup recorded a different service control result")
	}
	return nil
}

// RecordCancel applies a cancel's local decision to its target spawn through
// the core's passive record-cancel finalizer. Replay is stable; a different
// decision for the same cancel command conflicts.
func (client *Client) RecordCancel(ctx context.Context, record CancelRecord) error {
	if record.TargetCommandID == "" || record.CancelCommandID == "" || record.TargetEffectEpoch < 1 ||
		(record.Decision == "admitted") != (record.Obligation != nil) || (record.Decision != "admitted" && record.Decision != "not_applicable") {
		return errors.New("invalid cancel record")
	}
	body, err := json.Marshal(struct {
		CancelCommandID   string              `json:"cancel_command_id"`
		Decision          string              `json:"decision"`
		TargetEffectEpoch int64               `json:"target_effect_epoch"`
		Obligation        *ObligationHandover `json:"obligation"`
	}{record.CancelCommandID, record.Decision, record.TargetEffectEpoch, record.Obligation})
	if err != nil {
		return err
	}
	// The receipt's schema is not frozen yet (core-wire r1 §6); only its
	// success status is relied on until the real handler is pinned.
	var receipt json.RawMessage
	return client.request(ctx, http.MethodPost, "/v1/service-commands/"+url.PathEscape(record.TargetCommandID)+":record-cancel", body, http.StatusOK, &receipt)
}
