package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// CleanupReportLink is one link of an obligation revision as the manager
// journaled it, in the shape the core's control cleanup report takes.
type CleanupReportLink struct {
	Resource, ResourceID, Action, Disposition string
	ItemState, Reason                         string
	SubjectNamespace, SubjectValue            string
}

// CleanupReport is an obligation revision's one final result.
type CleanupReport struct {
	ControlID string
	Revision  int64
	Kind      string
	Outcome   string
	Links     []CleanupReportLink
}

// reportResourceKinds maps the manager's resource kinds to the wire's. A
// captured creator is a creator, and a disposition request with no exact
// conversation is reported as a native session item that was not performed.
var reportResourceKinds = map[string]string{
	ResourceController: "controller", ResourceProcess: "process", ResourceLaunchAttempt: "launch_attempt",
	ResourceReservation: "reservation", ResourceNativeSession: "native_session", ResourceCapturedCreator: "creator",
	ResourceInspection: "inspection", ResourceDispositionRequest: "native_session",
}

// CleanupReportFor builds a final obligation revision's report from its
// journaled links and decision, never from a command's outcome. The same
// control and revision always yield the same report, so a replay after a
// restart repeats the first request.
func (s *Store) CleanupReportFor(ctx context.Context, controlID string, revision int64) (CleanupReport, error) {
	control, found, err := s.BindingControl(ctx, controlID)
	if err != nil {
		return CleanupReport{}, err
	}
	if !found {
		return CleanupReport{}, ErrNotFound
	}
	kind := control.Source
	if kind == "operator" {
		kind = "remove"
	}
	var decision string
	var outcome sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT decision,outcome FROM obligation_results WHERE control_id=? AND revision=?`, controlID, revision).Scan(&decision, &outcome); err != nil {
		return CleanupReport{}, fmt.Errorf("read obligation revision: %w", err)
	}
	report := CleanupReport{ControlID: controlID, Revision: revision, Kind: kind, Links: []CleanupReportLink{}}
	if decision == "not_applicable" {
		report.Outcome = "not_applicable"
		return report, nil
	}
	if decision != "admitted" || !outcome.Valid {
		return CleanupReport{}, fmt.Errorf("obligation revision %s/%d is not final", controlID, revision)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT l.resource_id,r.kind,r.identity,l.required_action,l.disposition,COALESCE(r.pending_reason,'')
 FROM obligation_links l JOIN cleanup_resources r ON r.resource_id=l.resource_id
 WHERE l.control_id=? AND l.revision=? ORDER BY l.created_seq,l.resource_id`, controlID, revision)
	if err != nil {
		return CleanupReport{}, err
	}
	type linked struct {
		id, kind, identity, action, disposition, reason string
	}
	var links []linked
	for rows.Next() {
		var item linked
		if err := rows.Scan(&item.id, &item.kind, &item.identity, &item.action, &item.disposition, &item.reason); err != nil {
			rows.Close()
			return CleanupReport{}, err
		}
		links = append(links, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return CleanupReport{}, err
	}
	requested, _, _, err := s.ConversationDisposition(ctx, controlID, revision)
	if err != nil {
		return CleanupReport{}, err
	}
	proved := true
	for _, item := range links {
		wire, ok := reportResourceKinds[item.kind]
		if !ok {
			return CleanupReport{}, fmt.Errorf("cleanup resource %s has kind %q", item.id, item.kind)
		}
		if item.disposition == "pending" {
			return CleanupReport{}, fmt.Errorf("obligation revision %s/%d still has a pending link", controlID, revision)
		}
		link := CleanupReportLink{Resource: wire, ResourceID: item.id, Action: item.action, Disposition: item.disposition}
		if item.disposition != "satisfied" && item.disposition != "transferred" {
			proved = false
		}
		if item.kind == ResourceDispositionRequest {
			link.ItemState, link.Reason = "refused", item.reason
			if strings.HasSuffix(item.reason, "_unsupported") {
				link.ItemState = "unsupported"
			}
			proved = false
		} else if item.kind == ResourceNativeSession && (item.action == ActionRetain || item.action == ActionArchive || item.action == ActionDelete) {
			if err := s.nativeItem(ctx, control, requested, item.identity, item.action, item.disposition, &link); err != nil {
				return CleanupReport{}, err
			}
			if link.ItemState != "retained" && link.ItemState != "archived" && link.ItemState != "deleted" {
				proved = false
			}
		}
		report.Links = append(report.Links, link)
	}
	report.Outcome = "partial"
	if proved {
		report.Outcome = "cleaned"
	}
	if report.Outcome != outcome.String {
		return CleanupReport{}, fmt.Errorf("obligation revision %s/%d is stored %s but its links make it %s", controlID, revision, outcome.String, report.Outcome)
	}
	return report, nil
}

// nativeItem fills a native conversation link's item state. A requested
// archive or delete that was refused kept the conversation: it names the
// refusal, never claims the effect.
func (s *Store) nativeItem(ctx context.Context, control BindingControl, requested, identity, action, disposition string, link *CleanupReportLink) error {
	parts := strings.SplitN(identity, "|", 3)
	if len(parts) != 3 {
		return fmt.Errorf("native session identity %q is malformed", identity)
	}
	adapter, locator := parts[0], parts[2]
	exact := func() error {
		var namespace string
		if err := s.db.QueryRowContext(ctx, `SELECT subject_namespace FROM bindings WHERE adapter_id=? AND native_locator=? ORDER BY created_at LIMIT 1`, adapter, locator).Scan(&namespace); err != nil {
			return fmt.Errorf("the native identity of %s is not recorded: %w", identity, err)
		}
		link.SubjectNamespace, link.SubjectValue = namespace, locator
		return nil
	}
	switch disposition {
	case "unresolved_by_operator":
		link.ItemState = "unresolved_by_operator"
	case "not_performed":
		link.ItemState, link.Reason = "not_performed", "the native disposition definitely did not happen"
	case "satisfied", "transferred":
		switch action {
		case ActionDelete:
			link.ItemState = "deleted"
		case ActionArchive:
			link.ItemState = "archived"
			return exact()
		default:
			if requested == ConversationKeep || requested == "" {
				link.ItemState = "retained"
				return exact()
			}
			// Refused: the conversation was kept and the request names why.
			link.ItemState, link.Reason = "refused", "ownership_not_recorded_before_p3b"
			if control.BindingID != "" {
				binding, err := s.Get(ctx, control.BindingID)
				if err != nil {
					return err
				}
				if refusal := s.DispositionRefusal(binding, requested); refusal != "" {
					link.Reason = refusal
					if strings.HasSuffix(refusal, "_unsupported") {
						link.ItemState = "unsupported"
					}
				}
			}
		}
	default:
		return fmt.Errorf("native session link has disposition %q", disposition)
	}
	return nil
}
