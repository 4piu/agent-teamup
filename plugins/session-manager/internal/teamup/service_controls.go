package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// ServiceControl is one unconsumed remove control the core lists for this
// service: a member dismissal's control outbox row.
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
		if control.ControlID == "" || control.BindingID == "" || control.Kind != "remove" || control.TargetKind != "binding" ||
			!json.Valid(control.Options) || control.ControlID <= previous {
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

// ConsumeServiceControl marks a control held durably by this manager. The
// core requires this service's open ctl:<control_id> work hold on first
// consume; a replay returns the original consumption.
func (client *Client) ConsumeServiceControl(ctx context.Context, controlID string) error {
	var result struct {
		ControlID string `json:"control_id"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/service-controls/"+url.PathEscape(controlID)+":consume", nil, http.StatusOK, &result); err != nil {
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
