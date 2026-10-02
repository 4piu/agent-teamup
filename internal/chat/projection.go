package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

func (hub *liveHub) currentStatus(memberID, sessionID string) *CurrentAgentStatus {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	record := hub.statuses[memberID]
	if record == nil || record.sessionID != sessionID {
		return nil
	}
	status := cloneCurrentAgentStatus(record.current)
	if !hub.clock.Now().UTC().Before(status.FreshUntil) {
		decayAgentStatus(&status)
	}
	return &status
}

func (r *Repository) projectMemberLocked(ctx context.Context, database queryer, member *Member) error {
	member.Status = "offline"
	member.Reason = nil
	member.ObservedAt = nil
	member.DeliveryPaused = false
	if member.Kind == MemberHuman {
		if member.Online {
			member.Status = "online"
		}
		return nil
	}
	member.ControlMode = "byoc"
	if err := database.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM managed_delivery_fences WHERE member_id=? AND state='fenced'),
 coalesce((SELECT control_mode FROM agent_control_owners WHERE member_id=?),'byoc')`, member.ID, member.ID).Scan(&member.DeliveryPaused, &member.ControlMode); err != nil {
		return fmt.Errorf("project member delivery state: %w", err)
	}
	if !member.Online {
		return nil
	}
	member.Status = "unknown"
	if status := r.live.currentStatus(member.ID, member.CurrentSessionID); status != nil {
		member.Status = status.Status
		member.Reason = cloneReason(status.Reason)
		member.ObservedAt = status.ObservedAt
	}
	return nil
}
func reason(code, summary string) *Reason { return &Reason{Code: code, Summary: summary} }

func (r *Repository) admissionConditionTx(ctx context.Context, tx *sql.Tx, memberID, priority string) (string, *Reason, error) {
	member, err := getMemberTx(ctx, tx, memberID, "")
	if err != nil {
		return "", nil, err
	}
	// The current logical session is authenticated in memory as well as durably.
	online, err := r.onlineMemberIDsLocked(ctx, tx)
	if err != nil {
		return "", nil, err
	}
	member.Online = online[member.ID]
	if err := r.projectMemberLocked(ctx, tx, &member); err != nil {
		return "", nil, err
	}
	switch {
	case member.DeliveryPaused:
		return "deferred", reason("delivery_paused", "Message queued while delivery is paused."), nil
	case !member.Online:
		return "deferred", reason("recipient_offline", "Message queued until this identity reconnects."), nil
	case member.Status == "unavailable":
		return "deferred", cloneReason(member.Reason), nil
	}
	status := r.live.currentStatus(memberID, member.CurrentSessionID)
	support := NativeSupport{}
	if status != nil {
		support = status.NativeSupport
	}
	var unfinished bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_inputs WHERE recipient_member_id=? AND state='executing')", memberID).Scan(&unfinished); err != nil {
		return "", nil, err
	}
	if unfinished {
		return "deferred", reason("input_in_progress", "Current native input is awaiting its receipt."), nil
	}
	if member.Status == "busy" && priority == "normal" {
		return "deferred", reason("recipient_busy", "Message queued while recipient is busy."), nil
	}
	if member.Status == "busy" && priority == "priority" && !(support.Steer || support.Interrupt || support.Queue) {
		return "deferred", reason("priority_unsupported", "Priority input retained until an ordinary safe boundary."), nil
	}
	if member.Status == "idle" && !(support.Start || support.Queue) {
		return "deferred", reason("native_input_unsupported", "Recipient has no proven native input surface."), nil
	}
	if member.Status == "unknown" && !support.Queue {
		return "deferred", reason("activity_unknown", "Message queued until a safe native boundary is known."), nil
	}
	return "live", nil, nil
}
func (r *Repository) projectSendResultTx(ctx context.Context, tx *sql.Tx, result *SendMessageResult) error {
	result.Message.Priority = result.Message.Importance
	online, err := r.onlineMemberIDsLocked(ctx, tx)
	if err != nil {
		return err
	}
	result.RecipientResults = make([]RecipientResult, 0, len(result.Message.RecipientIDs))
	for _, id := range result.Message.RecipientIDs {
		member, err := getMemberTx(ctx, tx, id, "")
		if err != nil {
			return err
		}
		member.Online = online[id]
		if err := r.projectMemberLocked(ctx, tx, &member); err != nil {
			return err
		}
		item := RecipientResult{RecipientMemberID: id, Recipient: member, Disposition: "inbox"}
		if member.Kind == MemberAgent {
			var deliveryID, mode string
			var pendingReason, pendingPriority sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT d.delivery_id,d.dispatch_mode,d.pending_reason_json,d.pending_priority_result_json FROM deliveries d
JOIN delivery_creation_sequences cs ON cs.delivery_id=d.delivery_id WHERE d.message_id=? AND d.recipient_member_id=? ORDER BY cs.sequence DESC LIMIT 1`, result.Message.ID, id).Scan(&deliveryID, &mode, &pendingReason, &pendingPriority)
			if err != nil {
				return err
			}
			delivery, _, err := loadDeliveryExecutionTx(ctx, tx, deliveryID)
			if err != nil {
				return err
			}
			item.DeliveryID = &deliveryID
			var proof struct {
				Boundary       string          `json:"boundary"`
				PriorityResult *PriorityResult `json:"priority_result"`
				Reason         *Reason         `json:"reason"`
			}
			if len(delivery.Result) > 0 {
				if err := json.Unmarshal(delivery.Result, &proof); err != nil {
					return err
				}
				item.PriorityResult = proof.PriorityResult
			}
			switch delivery.State {
			case DeliveryPending:
				item.Disposition = "queued"
				location := "teamup"
				item.QueueLocation = &location
				if pendingReason.Valid {
					if err := json.Unmarshal([]byte(pendingReason.String), &item.Reason); err != nil {
						return err
					}
				}
				if pendingPriority.Valid {
					if err := json.Unmarshal([]byte(pendingPriority.String), &item.PriorityResult); err != nil {
						return err
					}
				}
			case DeliveryExecuting:
				item.Disposition = "awaiting_receipt"
				item.Reason = reason("receipt_pending", "Native input remains executing while its receipt is pending.")
			case DeliveryFailed, DeliveryCancelled, DeliveryOutcomeUnknown:
				item.Disposition = string(delivery.State)
				item.Reason = reason(delivery.TerminalCode, delivery.TerminalSummary)
			case DeliverySucceeded:
				item.Disposition = "accepted"
				item.PriorityResult = proof.PriorityResult
				item.Reason = proof.Reason
				switch proof.Boundary {
				case "native_queue":
					item.Disposition = "queued"
					location := "native"
					item.QueueLocation = &location
				case "steered":
					item.Disposition = "steered"
				case "interrupted_and_accepted":
					item.Disposition = "interrupted"
				}
			}
		}
		result.RecipientResults = append(result.RecipientResults, item)
	}
	return nil
}
