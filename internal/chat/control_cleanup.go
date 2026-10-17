package chat

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/4piu/agent-teamup/internal/identity"
)

var (
	// ErrControlReportConflict is a different result for an obligation
	// revision that already has one; it is recorded and never applied.
	ErrControlReportConflict = errors.New("control cleanup result conflicts with the recorded result")
	// ErrControlNotRecorded refuses a cleanup report whose obligation the core
	// has not recorded yet; the manager retries once it has.
	ErrControlNotRecorded = errors.New("the obligation is not recorded yet")
)

var controlReportKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)

var (
	cleanupKinds        = map[string]bool{"cancel": true, "remove": true, "dismissal": true, "abandon": true}
	cleanupResources    = map[string]bool{"controller": true, "process": true, "launch_attempt": true, "inspection": true, "reservation": true, "native_session": true, "creator": true}
	cleanupActions      = map[string]bool{"stop": true, "settle": true, "retain": true, "archive": true, "delete": true}
	cleanupDispositions = map[string]bool{"satisfied": true, "transferred": true, "not_performed": true, "unresolved_by_operator": true}
	cleanupItemStates   = map[string]bool{"retained": true, "archived": true, "deleted": true, "not_performed": true, "unsupported": true, "refused": true, "unresolved_by_operator": true}
)

// CleanupSubject is the native identity of a retained or archived conversation.
type CleanupSubject struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

// CleanupLink is one resource of an obligation revision as the manager
// journaled it. ItemState, Reason and Subject are pointers so that a present
// field is told apart from an absent one: where the wire does not call for a
// field, its presence is an error.
type CleanupLink struct {
	Resource    string          `json:"resource"`
	ResourceID  string          `json:"resource_id"`
	Action      string          `json:"action"`
	Disposition string          `json:"disposition"`
	ItemState   *string         `json:"item_state,omitempty"`
	Reason      *string         `json:"reason,omitempty"`
	Subject     *CleanupSubject `json:"subject,omitempty"`
}

// ControlCleanupReport is one obligation revision's final result.
type ControlCleanupReport struct {
	ReportKey string
	Revision  int64
	Kind      string
	Outcome   string
	Links     []CleanupLink
}

type ControlCleanupReceipt struct {
	ReportKey   string `json:"report_key"`
	Application string `json:"application"`
	Replayed    bool   `json:"replayed"`
}

type ControlCleanupReported struct {
	ControlID string                `json:"control_id"`
	Revision  int64                 `json:"revision"`
	Result    json.RawMessage       `json:"result"`
	Report    ControlCleanupReceipt `json:"report"`
}

// cleanupResult is the stored, canonical body without its report key. Field
// order is fixed, so equal results are byte-equal.
type cleanupResult struct {
	Revision int64         `json:"revision"`
	Kind     string        `json:"kind"`
	Outcome  string        `json:"outcome"`
	Links    []CleanupLink `json:"links"`
}

func (report ControlCleanupReport) canonical() (result, body []byte, err error) {
	links := report.Links
	if links == nil {
		links = []CleanupLink{}
	}
	result, err = json.Marshal(cleanupResult{Revision: report.Revision, Kind: report.Kind, Outcome: report.Outcome, Links: links})
	if err != nil {
		return nil, nil, err
	}
	body, err = json.Marshal(struct {
		ReportKey string `json:"report_key"`
		cleanupResult
	}{report.ReportKey, cleanupResult{Revision: report.Revision, Kind: report.Kind, Outcome: report.Outcome, Links: links}})
	return result, body, err
}

func invalidReport(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, args...))
}

// validate applies every wire field rule. It does not read the database.
func (report ControlCleanupReport) validate() error {
	if !controlReportKeyPattern.MatchString(report.ReportKey) {
		return invalidReport("report_key is invalid")
	}
	if report.Revision < 1 || report.Revision > 9007199254740991 {
		return invalidReport("revision must be a positive integer")
	}
	if !cleanupKinds[report.Kind] {
		return invalidReport("kind is invalid")
	}
	if report.Links == nil {
		return invalidReport("links is required")
	}
	seen := map[string]bool{}
	proved := true
	for _, link := range report.Links {
		if !cleanupResources[link.Resource] || link.ResourceID == "" || len(link.ResourceID) > 128 || !cleanupActions[link.Action] || !cleanupDispositions[link.Disposition] {
			return invalidReport("a link has an invalid resource, action or disposition")
		}
		identity := link.Resource + "\x00" + link.ResourceID + "\x00" + link.Action
		if seen[identity] {
			return invalidReport("links are unique by resource, resource_id and action")
		}
		seen[identity] = true
		if link.Disposition != "satisfied" && link.Disposition != "transferred" {
			proved = false
		}
		native := link.Resource == "native_session" && (link.Action == "retain" || link.Action == "archive" || link.Action == "delete")
		if !native {
			if link.ItemState != nil || link.Reason != nil || link.Subject != nil {
				return invalidReport("item_state, reason and subject apply only to a native session retain, archive or delete link")
			}
			continue
		}
		if link.ItemState == nil || !cleanupItemStates[*link.ItemState] {
			return invalidReport("a native session link needs a valid item_state")
		}
		state := *link.ItemState
		needsReason := state == "not_performed" || state == "unsupported" || state == "refused"
		needsSubject := state == "retained" || state == "archived"
		if needsReason != (link.Reason != nil) || (link.Reason != nil && (*link.Reason == "" || len(*link.Reason) > 512)) {
			return invalidReport("reason is required for not_performed, unsupported and refused, and forbidden otherwise")
		}
		if needsSubject != (link.Subject != nil) {
			return invalidReport("subject is required for retained and archived, and forbidden otherwise")
		}
		if link.Subject != nil && validateAgentInput(AgentSubject{Namespace: link.Subject.Namespace, Value: link.Subject.Value}, "Worker") != nil {
			return invalidReport("subject is invalid")
		}
		switch {
		case state == "retained" && (link.Action != "retain" || (link.Disposition != "satisfied" && link.Disposition != "transferred")),
			state == "archived" && (link.Action != "archive" || link.Disposition != "satisfied"),
			state == "deleted" && (link.Action != "delete" || link.Disposition != "satisfied"),
			state == "not_performed" && link.Disposition != "not_performed",
			state == "unresolved_by_operator" && link.Disposition != "unresolved_by_operator":
			return invalidReport("a native session item state disagrees with its action or disposition")
		}
		if state != "retained" && state != "archived" && state != "deleted" {
			proved = false
		}
	}
	switch report.Outcome {
	case "not_applicable":
		if report.Kind != "cancel" || len(report.Links) != 0 {
			return invalidReport("not_applicable is only a cancel with no links")
		}
	case "cleaned":
		if !proved {
			return invalidReport("outcome cleaned disagrees with the links")
		}
	case "partial":
		if proved {
			return invalidReport("outcome partial disagrees with the links")
		}
	default:
		return invalidReport("outcome is invalid")
	}
	return nil
}

// controlTarget is what the core knows of the obligation a report is for.
type controlTarget struct {
	serviceID string
	// revision is the obligation revision the core recorded; zero means any
	// revision a succeeded worker.remove result names (checked separately).
	revision  int64
	bindingID string
	decision  string
	outbox    bool
}

// ReportControlCleanup records an obligation revision's one final result. The
// result never changes: the same key and body replay, a new key with the same
// result is a duplicate, and a different result is retained as a conflict.
func (r *Repository) ReportControlCleanup(ctx context.Context, actor ManagedServiceActor, controlID string, report ControlCleanupReport) (ControlCleanupReported, error) {
	if identity.Validate(controlID, "ctl") != nil {
		return ControlCleanupReported{}, ErrInvalidRequest
	}
	if err := report.validate(); err != nil {
		return ControlCleanupReported{}, err
	}
	result, body, err := report.canonical()
	if err != nil {
		return ControlCleanupReported{}, err
	}
	digest := sha256.Sum256(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := ControlCleanupReported{ControlID: controlID, Revision: report.Revision, Result: result,
		Report: ControlCleanupReceipt{ReportKey: report.ReportKey}}
	conflict := false
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		target, err := r.controlReportTargetTx(ctx, tx, actor.ServiceID, controlID, report)
		if err != nil {
			return err
		}
		var stored []byte
		var application, storedResult string
		err = tx.QueryRowContext(ctx, `SELECT l.request_digest_sha256,l.application,r.result_json FROM service_control_report_ledger l
JOIN service_control_results r ON r.control_id=l.control_id AND r.revision=l.revision WHERE l.control_id=? AND l.revision=? AND l.report_key=?`,
			controlID, report.Revision, report.ReportKey).Scan(&stored, &application, &storedResult)
		if err == nil {
			if string(stored) != string(digest[:]) {
				return ErrIdempotencyConflict
			}
			out.Report.Application, out.Report.Replayed = application, true
			out.Result = json.RawMessage(storedResult)
			conflict = application == "conflict_recorded"
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := r.checkControlReportStateTx(ctx, tx, controlID, report, target); err != nil {
			return err
		}
		now := r.now().UnixMicro()
		err = tx.QueryRowContext(ctx, `SELECT result_json FROM service_control_results WHERE control_id=? AND revision=?`, controlID, report.Revision).Scan(&storedResult)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			application = "applied"
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_control_results(control_id,revision,service_id,kind,outcome,result_json,report_key,service_session_id,created_at_us) VALUES(?,?,?,?,?,?,?,?,?)`,
				controlID, report.Revision, actor.ServiceID, report.Kind, report.Outcome, string(result), report.ReportKey, actor.SessionID, now); err != nil {
				return err
			}
			if target.outbox {
				if _, err := tx.ExecContext(ctx, `UPDATE control_outbox SET result_json=? WHERE control_id=? AND result_json IS NULL`, string(result), controlID); err != nil {
					return err
				}
			}
		case err != nil:
			return err
		case storedResult == string(result):
			application = "duplicate"
		default:
			application, conflict = "conflict_recorded", true
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_control_report_ledger(control_id,revision,report_key,service_id,service_session_id,request_digest_sha256,application,body_json,received_at_us) VALUES(?,?,?,?,?,?,?,?,?)`,
			controlID, report.Revision, report.ReportKey, actor.ServiceID, actor.SessionID, digest[:], application, string(body), now); err != nil {
			return err
		}
		if conflict {
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_control_report_conflicts(control_id,revision,report_key,service_session_id,result_json,created_at_us) VALUES(?,?,?,?,?,?)`,
				controlID, report.Revision, report.ReportKey, actor.SessionID, string(result), now); err != nil {
				return err
			}
			out.Result = json.RawMessage(storedResult)
		} else if application == "duplicate" {
			out.Result = json.RawMessage(storedResult)
		}
		out.Report.Application = application
		return nil
	})
	if err == nil && conflict {
		err = ErrControlReportConflict
	}
	return out, err
}

// controlReportTargetTx finds the obligation by its kind and checks that the
// calling service owns it. It reads nothing about the report's revision or the
// obligation's state, so an exact replay can be answered before those checks.
func (r *Repository) controlReportTargetTx(ctx context.Context, tx *sql.Tx, serviceID, controlID string, report ControlCleanupReport) (controlTarget, error) {
	var target controlTarget
	switch report.Kind {
	case "dismissal":
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT b.service_id,c.binding_id FROM control_outbox c JOIN worker_bindings b ON b.binding_id=c.binding_id WHERE c.control_id=?`, controlID).Scan(&owner, &target.bindingID)
		if err != nil {
			return target, notFoundOr(err)
		}
		target.serviceID, target.outbox = owner, true
	case "abandon":
		var binding sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT service_id,binding_id FROM service_command_abandon_controls WHERE control_id=?`, controlID).Scan(&target.serviceID, &binding)
		if err != nil {
			return target, notFoundOr(err)
		}
		target.bindingID = binding.String
	case "cancel":
		err := tx.QueryRowContext(ctx, `SELECT service_id,obligation_revision,decision FROM service_command_cancel_records WHERE obligation_id=?`, controlID).Scan(&target.serviceID, &target.revision, &target.decision)
		if err != nil {
			return target, notFoundOr(err)
		}
	case "remove":
		// A manager-local obligation: the core's record of it is a succeeded
		// worker.remove command whose result names the control and revision.
		var arguments string
		err := tx.QueryRowContext(ctx, `SELECT arguments_json FROM plugin_service_commands WHERE service_id=? AND operation_id='worker.remove' AND state='succeeded'
 AND json_extract(result_json,'$.control_id')=? AND json_extract(result_json,'$.revision')=? ORDER BY creation_sequence LIMIT 1`, serviceID, controlID, report.Revision).Scan(&arguments)
		if errors.Is(err, sql.ErrNoRows) {
			return target, ErrControlNotRecorded
		}
		if err != nil {
			return target, err
		}
		var request struct {
			BindingID string `json:"binding_id"`
		}
		if json.Unmarshal([]byte(arguments), &request) != nil || request.BindingID == "" {
			return target, fmt.Errorf("%w: worker.remove request names no binding", ErrInvariant)
		}
		target.serviceID, target.bindingID, target.revision = serviceID, request.BindingID, report.Revision
	}
	if target.serviceID != serviceID {
		return target, ErrForbidden
	}
	return target, nil
}

func notFoundOr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// checkControlReportStateTx applies the obligation's state rules to a new
// report: the control is consumed (dismissal, abandon), the revision exists,
// the cancel's recorded decision agrees with the outcome, and a removed or
// dismissed binding is retired.
func (r *Repository) checkControlReportStateTx(ctx context.Context, tx *sql.Tx, controlID string, report ControlCleanupReport, target controlTarget) error {
	switch report.Kind {
	case "dismissal", "abandon":
		var revision int64
		err := tx.QueryRowContext(ctx, `SELECT obligation_revision FROM service_control_handovers WHERE control_id=?`, controlID).Scan(&revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrControlNotConsumed
		}
		if err != nil {
			return err
		}
		target.revision = revision
	case "cancel":
		if (target.decision == "not_applicable") != (report.Outcome == "not_applicable") {
			return invalidReport("outcome disagrees with the cancel's recorded decision")
		}
	}
	if report.Revision != target.revision {
		return invalidReport("revision is not an obligation revision of this control")
	}
	if report.Kind == "dismissal" || report.Kind == "remove" {
		var retired bool
		if err := tx.QueryRowContext(ctx, `SELECT retired_at_us IS NOT NULL FROM worker_bindings WHERE binding_id=?`, target.bindingID).Scan(&retired); err != nil {
			return notFoundOr(err)
		}
		if !retired {
			return ErrBindingNotRetired
		}
	}
	return nil
}
