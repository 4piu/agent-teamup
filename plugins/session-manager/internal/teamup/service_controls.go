package teamup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
// target spawn by the core's record-cancel finalizer. Obligation is required for
// both decisions.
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

// CleanupSubject is the exact native identity of a retained or archived
// conversation.
type CleanupSubject struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

// CleanupLink is one resource of an obligation revision, as the manager
// journaled it. ItemState, Reason and Subject belong to a native conversation
// link and are present only where the wire requires them.
type CleanupLink struct {
	Resource    string          `json:"resource"`
	ResourceID  string          `json:"resource_id"`
	Action      string          `json:"action"`
	Disposition string          `json:"disposition"`
	ItemState   string          `json:"item_state,omitempty"`
	Reason      string          `json:"reason,omitempty"`
	Subject     *CleanupSubject `json:"subject,omitempty"`
}

// CleanupReport is the one result of an obligation revision. Its key is
// generated before the request and scoped to the control and revision.
type CleanupReport struct {
	Key      string
	Revision int64
	Kind     string
	Outcome  string
	Links    []CleanupLink
}

var cleanupReportKinds = map[string]bool{"cancel": true, "remove": true, "dismissal": true, "abandon": true}
var cleanupResources = map[string]bool{"controller": true, "process": true, "launch_attempt": true, "inspection": true, "reservation": true, "native_session": true, "creator": true}
var cleanupActions = map[string]bool{"stop": true, "settle": true, "retain": true, "archive": true, "delete": true}
var cleanupDispositions = map[string]bool{"satisfied": true, "transferred": true, "not_performed": true, "unresolved_by_operator": true}
var cleanupItemStates = map[string]bool{"retained": true, "archived": true, "deleted": true, "not_performed": true, "unsupported": true, "refused": true, "unresolved_by_operator": true}

// validate applies the wire's field rules before a request is sent, so the
// manager never reports a body the core is bound to refuse.
func (report CleanupReport) validate() error {
	if report.Key == "" || len(report.Key) > 128 || report.Revision < 1 || !cleanupReportKinds[report.Kind] {
		return errors.New("invalid cleanup report identity")
	}
	switch report.Outcome {
	case "cleaned", "partial":
	case "not_applicable":
		if report.Kind != "cancel" || len(report.Links) != 0 {
			return errors.New("only a cancel obligation with no links is not applicable")
		}
	default:
		return errors.New("invalid cleanup outcome")
	}
	seen := map[string]bool{}
	for _, link := range report.Links {
		if !cleanupResources[link.Resource] || link.ResourceID == "" || !cleanupActions[link.Action] || !cleanupDispositions[link.Disposition] {
			return errors.New("invalid cleanup link")
		}
		identity := link.Resource + "\x00" + link.ResourceID + "\x00" + link.Action
		if seen[identity] {
			return errors.New("duplicate cleanup link")
		}
		seen[identity] = true
		native := link.Resource == "native_session" && (link.Action == "retain" || link.Action == "archive" || link.Action == "delete")
		needsReason := link.ItemState == "not_performed" || link.ItemState == "unsupported" || link.ItemState == "refused"
		needsSubject := link.ItemState == "retained" || link.ItemState == "archived"
		switch {
		case native != (link.ItemState != "") || (link.ItemState != "" && !cleanupItemStates[link.ItemState]):
			return errors.New("cleanup link item state does not match its resource")
		case needsReason != (link.Reason != "") || len(link.Reason) > 512:
			return errors.New("cleanup link reason does not match its item state")
		case needsSubject != (link.Subject != nil) || (link.Subject != nil && (link.Subject.Namespace == "" || link.Subject.Value == "")):
			return errors.New("cleanup link subject does not match its item state")
		}
	}
	return nil
}

// ReportControlCleanup reports one obligation revision's final cleanup. A 200
// whose control, revision and report key match acknowledges it, and so does a
// 409 resource_conflict carrying the same key with application
// conflict_recorded. Every other answer leaves the report pending.
func (client *Client) ReportControlCleanup(ctx context.Context, controlID string, report CleanupReport) (string, error) {
	if controlID == "" || strings.Contains(controlID, "/") {
		return "", errors.New("invalid control ID")
	}
	if err := report.validate(); err != nil {
		return "", err
	}
	links := report.Links
	if links == nil {
		links = []CleanupLink{}
	}
	body, err := json.Marshal(struct {
		ReportKey string        `json:"report_key"`
		Revision  int64         `json:"revision"`
		Kind      string        `json:"kind"`
		Outcome   string        `json:"outcome"`
		Links     []CleanupLink `json:"links"`
	}{report.Key, report.Revision, report.Kind, report.Outcome, links})
	if err != nil {
		return "", err
	}
	var result struct {
		ControlID string          `json:"control_id"`
		Revision  int64           `json:"revision"`
		Result    json.RawMessage `json:"result"`
		Report    ReportReceipt   `json:"report"`
	}
	err = client.request(ctx, http.MethodPost, "/v1/service-controls/"+url.PathEscape(controlID)+":report-result", body, http.StatusOK, &result)
	if err != nil {
		if recordedConflict(err, report.Key) {
			return "conflict_recorded", nil
		}
		return "", err
	}
	if result.ControlID != controlID || result.Revision != report.Revision || result.Report.ReportKey != report.Key ||
		(result.Report.Application != "applied" && result.Report.Application != "duplicate") {
		return "", errors.New("Teamup recorded a different control cleanup result")
	}
	return result.Report.Application, nil
}

// RecordCancel applies a cancel's local decision to its target spawn through
// the core's passive record-cancel finalizer. Replay is stable; a different
// decision for the same cancel command conflicts.
func (client *Client) RecordCancel(ctx context.Context, record CancelRecord) error {
	// Both decisions name the cancel's obligation: a not-applicable cancel's
	// obligation is final at once, and its cleanup report follows.
	if record.TargetCommandID == "" || record.CancelCommandID == "" || record.TargetEffectEpoch < 1 || record.Obligation == nil ||
		(record.Decision != "admitted" && record.Decision != "not_applicable") {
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
