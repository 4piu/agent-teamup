package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

var (
	ErrCleanupHoldRequired       = errors.New("an open cleanup hold is required")
	ErrControlNotConsumed        = errors.New("control is not consumed")
	ErrBindingNotRetired         = errors.New("binding is not retired")
	ErrControlResultConflict     = errors.New("control result conflicts with the recorded result")
	ErrNativeDeletionUnsupported = errors.New("native session deletion is not supported")
)

type ServiceControlOptions struct {
	DeleteNativeSession bool `json:"delete_native_session"`
}

type ServiceControl struct {
	ControlID           string                `json:"control_id"`
	TargetKind          string                `json:"target_kind"`
	BindingID           string                `json:"binding_id"`
	MemberID            string                `json:"member_id"`
	MemberEpochCaptured int64                 `json:"member_epoch_captured"`
	Kind                string                `json:"kind"`
	Options             ServiceControlOptions `json:"options"`
	DismissalID         string                `json:"dismissal_id"`
	CreatedAt           time.Time             `json:"created_at"`
	TargetCommandID     string                `json:"target_command_id,omitempty"`
	EffectEpochCaptured int64                 `json:"effect_epoch_captured,omitempty"`
	EffectEpochAfter    int64                 `json:"effect_epoch_after,omitempty"`
}

type ServiceControlPage struct {
	Controls  []ServiceControl `json:"controls"`
	NextAfter *string          `json:"next_after"`
}

type ServiceControlConsumed struct {
	ControlID  string    `json:"control_id"`
	ConsumedAt time.Time `json:"consumed_at"`
	Replayed   bool      `json:"replayed"`
}

type ServiceControlHandover struct {
	ObligationID       string `json:"obligation_id"`
	ObligationRevision int64  `json:"obligation_revision"`
	HoldID             string `json:"hold_id"`
}

// CleanupNativeSession distinguishes a retained exact conversation from a
// positively proved pre-creation no-effect. Absence of a locator proves neither.
type CleanupNativeSession struct {
	State            string  `json:"state"`
	SubjectNamespace *string `json:"subject_namespace"`
	SubjectValue     *string `json:"subject_value"`
}

type CleanupCreators struct {
	State string `json:"state"`
	Count int64  `json:"count"`
}

type ServiceControlSummary struct {
	ControllerProcess string               `json:"controller_process"`
	NativeSession     CleanupNativeSession `json:"native_session"`
	Deletion          string               `json:"deletion"`
	Creators          CleanupCreators      `json:"creators"`
}

type ServiceControlReported struct {
	ControlID string                `json:"control_id"`
	Result    ServiceControlSummary `json:"result"`
	Replayed  bool                  `json:"replayed"`
}

func (summary ServiceControlSummary) validate() error {
	if summary.ControllerProcess != "proved" || summary.Creators.State != "resolved" || summary.Creators.Count < 0 ||
		(summary.Deletion != "not_requested" && summary.Deletion != "unsupported") {
		return ErrInvalidRequest
	}
	native := summary.NativeSession
	switch native.State {
	case "retained":
		if native.SubjectNamespace == nil || native.SubjectValue == nil || validateAgentInput(AgentSubject{Namespace: *native.SubjectNamespace, Value: *native.SubjectValue}, "Worker") != nil {
			return ErrInvalidRequest
		}
	case "no_effect":
		if native.SubjectNamespace != nil || native.SubjectValue != nil {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}
	return nil
}

// ListServiceControls returns the current unconsumed live set. Each completed
// traversal must restart without after: random IDs are not a high watermark.
func (r *Repository) ListServiceControls(ctx context.Context, actor ManagedServiceActor, limit int, after string) (ServiceControlPage, error) {
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 100 || (after != "" && identity.Validate(after, "ctl") != nil) {
		return ServiceControlPage{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	page := ServiceControlPage{Controls: []ServiceControl{}}
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT control_id,target_kind,binding_id,member_id,member_epoch_captured,kind,options_json,dismissal_id,created_at_us,target_command_id,effect_epoch_captured,effect_epoch_after FROM (
SELECT c.control_id,c.target_kind,c.binding_id,c.member_id,c.member_epoch_captured,c.kind,c.options_json,c.dismissal_id,c.created_at_us,'' target_command_id,0 effect_epoch_captured,0 effect_epoch_after
FROM control_outbox c JOIN worker_bindings b ON b.binding_id=c.binding_id WHERE b.service_id=? AND c.consumed_at_us IS NULL
UNION ALL
SELECT a.control_id,a.target_kind,COALESCE(a.binding_id,''),COALESCE(a.member_id,''),COALESCE(a.member_epoch,0),a.kind,'{"delete_native_session":false}','',a.created_at_us,a.command_id,a.target_effect_epoch,a.target_effect_epoch+1
FROM service_command_abandon_controls a WHERE a.service_id=? AND a.consumed_at_us IS NULL)
WHERE control_id>? ORDER BY control_id LIMIT ?`, actor.ServiceID, actor.ServiceID, after, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var control ServiceControl
			var options string
			var created int64
			if err := rows.Scan(&control.ControlID, &control.TargetKind, &control.BindingID, &control.MemberID, &control.MemberEpochCaptured, &control.Kind, &options, &control.DismissalID, &created, &control.TargetCommandID, &control.EffectEpochCaptured, &control.EffectEpochAfter); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(options), &control.Options); err != nil {
				return fmt.Errorf("%w: control options: %v", ErrInvariant, err)
			}
			control.CreatedAt = fromUnixMicro(created)
			page.Controls = append(page.Controls, control)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page.Controls) > limit {
			page.Controls = page.Controls[:limit]
			last := page.Controls[limit-1].ControlID
			page.NextAfter = &last
		}
		return nil
	})
	return page, err
}

type ownedServiceControl struct {
	BindingID string
	Options   ServiceControlOptions
	Consumed  sql.NullInt64
	Result    sql.NullString
}

func loadOwnedServiceControlTx(ctx context.Context, tx *sql.Tx, serviceID, controlID string) (ownedServiceControl, error) {
	var control ownedServiceControl
	var owner sql.NullString
	var options string
	err := tx.QueryRowContext(ctx, `SELECT c.binding_id, b.service_id, c.options_json, c.consumed_at_us, c.result_json
FROM control_outbox c JOIN worker_bindings b ON b.binding_id = c.binding_id WHERE c.control_id = ?`, controlID).
		Scan(&control.BindingID, &owner, &options, &control.Consumed, &control.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return control, ErrNotFound
	}
	if err != nil {
		return control, err
	}
	if owner.String != serviceID {
		return control, ErrForbidden
	}
	if err := json.Unmarshal([]byte(options), &control.Options); err != nil {
		return control, fmt.Errorf("%w: control options: %v", ErrInvariant, err)
	}
	return control, nil
}

func (r *Repository) ConsumeServiceControl(ctx context.Context, actor ManagedServiceActor, controlID string, handovers ...ServiceControlHandover) (ServiceControlConsumed, error) {
	if identity.Validate(controlID, "ctl") != nil {
		return ServiceControlConsumed{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result := ServiceControlConsumed{ControlID: controlID}
	var handover ServiceControlHandover
	if len(handovers) == 1 {
		handover = handovers[0]
	} else if len(handovers) != 0 {
		return result, ErrInvalidRequest
	}
	if handover.ObligationID == "" || handover.ObligationRevision < 1 || handover.HoldID == "" {
		// Compatibility for direct callers predating the explicit HTTP tuple.
		handover = ServiceControlHandover{ObligationID: controlID, ObligationRevision: 1, HoldID: "ctl:" + controlID}
	}
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		var existing ServiceControlHandover
		var consumed int64
		err := tx.QueryRowContext(ctx, `SELECT obligation_id,obligation_revision,hold_id,consumed_at_us FROM service_control_handovers WHERE control_id=?`, controlID).Scan(&existing.ObligationID, &existing.ObligationRevision, &existing.HoldID, &consumed)
		if err == nil {
			if existing != handover {
				return ErrControlResultConflict
			}
			result.ConsumedAt, result.Replayed = fromUnixMicro(consumed), true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var serviceID string
		var created int64
		var table string
		err = tx.QueryRowContext(ctx, `SELECT b.service_id,c.created_at_us FROM control_outbox c JOIN worker_bindings b ON b.binding_id=c.binding_id WHERE c.control_id=? AND c.consumed_at_us IS NULL`, controlID).Scan(&serviceID, &created)
		if errors.Is(err, sql.ErrNoRows) {
			table = "service_command_abandon_controls"
			err = tx.QueryRowContext(ctx, `SELECT service_id,created_at_us FROM service_command_abandon_controls WHERE control_id=? AND consumed_at_us IS NULL`, controlID).Scan(&serviceID, &created)
		} else {
			table = "control_outbox"
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if serviceID != actor.ServiceID {
			return ErrForbidden
		}
		var held bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_work_holds WHERE service_id = ? AND hold_id = ? AND released_at_us IS NULL)`, actor.ServiceID, handover.HoldID).Scan(&held); err != nil {
			return err
		}
		if !held {
			return ErrCleanupHoldRequired
		}
		consumed = max(created, r.now().UnixMicro())
		_, err = tx.ExecContext(ctx, `INSERT INTO service_control_handovers(control_id,service_id,obligation_id,obligation_revision,hold_id,consumed_at_us) VALUES(?,?,?,?,?,?)`, controlID, actor.ServiceID, handover.ObligationID, handover.ObligationRevision, handover.HoldID, consumed)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE `+table+` SET consumed_at_us=? WHERE control_id=?`, consumed, controlID); err != nil {
			return err
		}
		result.ConsumedAt = fromUnixMicro(consumed)
		return nil
	})
	return result, err
}

// ReportServiceControlResult records a final attestation, not native proof
// derived by the core. Conflicts commit independently of the error response.
func (r *Repository) ReportServiceControlResult(ctx context.Context, actor ManagedServiceActor, controlID string, summary ServiceControlSummary) (ServiceControlReported, error) {
	if identity.Validate(controlID, "ctl") != nil {
		return ServiceControlReported{}, ErrInvalidRequest
	}
	if err := summary.validate(); err != nil {
		return ServiceControlReported{}, err
	}
	canonical, err := json.Marshal(summary)
	if err != nil {
		return ServiceControlReported{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	result := ServiceControlReported{ControlID: controlID, Result: summary}
	conflict := false
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeCleanupServiceTx(ctx, tx, actor); err != nil {
			return err
		}
		control, err := loadOwnedServiceControlTx(ctx, tx, actor.ServiceID, controlID)
		if err != nil {
			return err
		}
		if control.Result.Valid {
			var original ServiceControlSummary
			if err := json.Unmarshal([]byte(control.Result.String), &original); err != nil {
				return fmt.Errorf("%w: control result: %v", ErrInvariant, err)
			}
			prior, err := json.Marshal(original)
			if err != nil {
				return err
			}
			if string(prior) == string(canonical) {
				result.Replayed = true
				return nil
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO control_result_conflicts(control_id, service_session_id, result_json, created_at_us) VALUES(?, ?, ?, ?)`, controlID, actor.SessionID, string(canonical), r.now().UnixMicro())
			conflict = err == nil
			return err
		}
		if !control.Consumed.Valid {
			return ErrControlNotConsumed
		}
		binding, err := loadWorkerBindingTx(ctx, tx, control.BindingID)
		if err != nil {
			return err
		}
		var retired bool
		if err := tx.QueryRowContext(ctx, "SELECT retired_at_us IS NOT NULL FROM worker_bindings WHERE binding_id = ?", control.BindingID).Scan(&retired); err != nil {
			return err
		}
		if !retired {
			return ErrBindingNotRetired
		}
		if control.Options.DeleteNativeSession != (summary.Deletion == "unsupported") {
			return ErrInvalidRequest
		}
		known := binding.Subject
		if binding.MemberID != "" {
			var subject AgentSubject
			if err := tx.QueryRowContext(ctx, "SELECT connector_namespace, connector_subject_value FROM agent_members WHERE member_id = ?", binding.MemberID).Scan(&subject.Namespace, &subject.Value); err != nil {
				return err
			}
			known = &subject
		}
		if known != nil && (summary.NativeSession.State != "retained" || *summary.NativeSession.SubjectNamespace != known.Namespace || *summary.NativeSession.SubjectValue != known.Value) {
			return ErrInvalidRequest
		}
		_, err = tx.ExecContext(ctx, "UPDATE control_outbox SET result_json = ? WHERE control_id = ?", string(canonical), controlID)
		return err
	})
	if err == nil && conflict {
		err = ErrControlResultConflict
	}
	return result, err
}
