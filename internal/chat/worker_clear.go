package chat

import (
	"context"
	"database/sql"
	"errors"
)

// mayReplaceWorkerConversationTx grants the one owner-requested exception to
// pinned native identity. A stopped clear may defer creation to the next
// acquire; its successful receipt must be newer than the previous acquisition.
func (r *Repository) mayReplaceWorkerConversationTx(ctx context.Context, tx *sql.Tx, actor ManagedServiceActor, request ManagedControlClaimRequest, binding workerBinding) (bool, error) {
	if !validEffectAuthority(request.EffectAuthority) {
		return false, nil
	}
	owner, err := loadManagedControlTx(ctx, tx, binding.MemberID)
	if err != nil {
		return false, err
	}
	if owner == nil || owner.ControlMode != "byoc" || owner.BindingID != request.BindingID || owner.ServiceID != actor.ServiceID {
		return false, nil
	}
	if request.Subject.Namespace == "" {
		return false, nil
	}
	member, err := getMemberTx(ctx, tx, binding.MemberID, "")
	if err != nil {
		return false, err
	}
	if request.Subject.Namespace != member.ConnectorNamespace {
		return false, nil
	}
	if _, err := findLiveAgentBySubjectTx(ctx, tx, request.Subject); err == nil {
		return false, ErrBindingConflict
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	if retired, err := subjectHasRetiredRowsTx(ctx, tx, request.Subject); err != nil {
		return false, err
	} else if retired {
		return false, ErrMemberDismissed
	}
	var operation string
	if err := tx.QueryRowContext(ctx, `SELECT operation_id FROM plugin_service_commands WHERE command_id=? AND service_id=?`, request.EffectAuthority.CommandID, actor.ServiceID).Scan(&operation); err != nil {
		return false, err
	}
	if operation == "worker.clear" {
		return true, nil
	}
	if operation != "controller.acquire" {
		return false, nil
	}
	var cleared bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM plugin_service_commands c WHERE c.service_id=? AND c.operation_id='worker.clear' AND c.state='succeeded' AND json_extract(c.arguments_json,'$.binding_id')=? AND json_extract(c.result_json,'$.native_conversation_id') IS NULL AND c.created_at_us>COALESCE((SELECT created_at_us FROM plugin_service_commands WHERE command_id=?),0))`, actor.ServiceID, request.BindingID, owner.EffectAuthority.CommandID).Scan(&cleared)
	return cleared, err
}
