package chat

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

type privateInput struct {
	DeliveryInput
	OwnerSessionID  string
	PauseGeneration int64
	Assertion       []byte
	NativeSupport   NativeSupport
}

func loadInputTx(ctx context.Context, tx *sql.Tx, id string) (privateInput, error) {
	var input privateInput
	var created int64
	var assertion, receipt, support sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT input_id,recipient_member_id,owner_session_id,coalesce(kind,''),coalesce(priority,''),state,revision,coalesce(delivery_count,0),coalesce(pause_generation,0),coalesce(created_at_us,0),original_assertion_json,receipt_json,native_support_json FROM delivery_inputs WHERE input_id=?`, id).Scan(&input.ID, &input.RecipientMemberID, &input.OwnerSessionID, &input.Kind, &input.Priority, &input.State, &input.Revision, &input.DeliveryCount, &input.PauseGeneration, &created, &assertion, &receipt, &support)
	if errors.Is(err, sql.ErrNoRows) {
		return privateInput{}, ErrNotFound
	}
	if err != nil {
		return privateInput{}, err
	}
	input.CreatedAt = fromUnixMicro(created)
	input.Assertion = []byte(assertion.String)
	if support.Valid {
		if err := json.Unmarshal([]byte(support.String), &input.NativeSupport); err != nil {
			return privateInput{}, err
		}
	}
	if receipt.Valid {
		if err := json.Unmarshal([]byte(receipt.String), &input.Receipt); err != nil {
			return privateInput{}, err
		}
	}
	return input, nil
}
func (r *Repository) authorizeInputActorTx(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if actor.Role != session.RoleAgent || actor.MemberID == "" || actor.SessionID == "" {
		return ErrForbidden
	}
	return r.authorizeDeliveryAgentTx(ctx, tx, session.Session{ID: actor.SessionID, Role: actor.Role, ActingMemberID: actor.MemberID})
}

func (r *Repository) StartDeliveryInput(ctx context.Context, actor Actor, request StartDeliveryInputRequest) (StartDeliveryInputResult, error) {
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return StartDeliveryInputResult{}, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	switch request.Kind {
	case "live":
		if identity.Validate(request.DeliveryID, "del") != nil || request.ExpectedRevision < 1 {
			return StartDeliveryInputResult{}, ErrInvalidRequest
		}
	case "backlog":
		if request.DeliveryID != "" || request.ExpectedRevision != 0 {
			return StartDeliveryInputResult{}, ErrInvalidRequest
		}
	default:
		return StartDeliveryInputResult{}, ErrInvalidRequest
	}
	// An executing input is a durable hold.
	releaseHold, err := r.reserveHold(ctx)
	if err != nil {
		return StartDeliveryInputResult{}, err
	}
	defer releaseHold()
	canonical, err := json.Marshal(request)
	if err != nil {
		return StartDeliveryInputResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.flushPendingTerminals(ctx); err != nil {
		return StartDeliveryInputResult{}, err
	}
	var result StartDeliveryInputResult
	var committedError error
	err = r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeInputActorTx(ctx, tx, actor); err != nil {
			return err
		}
		var saved sql.NullString
		var inputID sql.NullString
		var consumed bool
		err := tx.QueryRowContext(ctx, "SELECT request_json,input_id,consumed FROM delivery_input_start_keys WHERE owner_session_id=? AND idempotency_key=?", actor.SessionID, request.IdempotencyKey).Scan(&saved, &inputID, &consumed)
		if err == nil {
			if consumed {
				return ErrInputConsumed
			}
			if !bytes.Equal([]byte(saved.String), canonical) {
				return ErrIdempotencyConflict
			}
			result.Replayed = true
			if inputID.Valid {
				input, err := loadInputTx(ctx, tx, inputID.String)
				if err != nil {
					return err
				}
				if input.State == "consumed" {
					return ErrInputConsumed
				}
				result.Input = &input.DeliveryInput
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := rejectManagedFenceTx(ctx, tx, actor.MemberID); err != nil {
			return err
		}
		var unfinished bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM delivery_inputs WHERE recipient_member_id=? AND state='executing')", actor.MemberID).Scan(&unfinished); err != nil {
			return err
		}
		if unfinished {
			return ErrInputBusy
		}
		priority := "normal"
		if request.Kind == "live" {
			delivery, _, err := loadDeliveryExecutionTx(ctx, tx, request.DeliveryID)
			if err != nil {
				return err
			}
			if delivery.RecipientMemberID != actor.MemberID {
				return ErrForbidden
			}
			if delivery.Revision != request.ExpectedRevision {
				return ErrStaleRevision
			}
			if delivery.State != DeliveryPending {
				return ErrDeliveryAlreadyStarted
			}
			var channelID, mode string
			var accepted int64
			if err := tx.QueryRowContext(ctx, `SELECT m.channel_id,d.priority,m.accepted_sequence,d.dispatch_mode FROM messages m JOIN deliveries d ON d.message_id=m.message_id WHERE d.delivery_id=?`, delivery.ID).Scan(&channelID, &priority, &accepted, &mode); err != nil {
				return err
			}
			if _, deleting := r.deletingChannels[channelID]; deleting {
				return ErrChannelBusy
			}
			if mode != "live" {
				return ErrInputNotReady
			}
			if priority == "normal" {
				var older bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deliveries d JOIN messages m ON m.message_id=d.message_id WHERE d.recipient_member_id=? AND d.state='pending' AND d.dispatch_mode='deferred' AND m.accepted_sequence<?)`, actor.MemberID, accepted).Scan(&older); err != nil {
					return err
				}
				if older {
					why, _ := json.Marshal(reason("older_backlog", "Ordinary input waits for the combined retained backlog."))
					if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET dispatch_mode='deferred',pending_reason_json=? WHERE delivery_id=?", string(why), delivery.ID); err != nil {
						return err
					}
					committedError = ErrInputNotReady
					return nil
				}
			}
		}
		member, err := getMemberTx(ctx, tx, actor.MemberID, "")
		if err != nil {
			return err
		}
		member.Online = true
		if err := r.projectMemberLocked(ctx, tx, &member); err != nil {
			return err
		}
		status := r.live.currentStatus(actor.MemberID, actor.SessionID)
		support := NativeSupport{}
		if status != nil {
			support = status.NativeSupport
		}
		ready := member.Status != "unavailable" && ((member.Status == "idle" && (support.Start || support.Queue)) || support.Queue || (request.Kind == "live" && priority == "priority" && member.Status == "busy" && (support.Steer || support.Interrupt)))
		if !ready {
			return ErrInputNotReady
		}
		query := `SELECT d.delivery_id,d.revision,m.channel_id FROM deliveries d JOIN messages m ON m.message_id=d.message_id JOIN delivery_creation_sequences cs ON cs.delivery_id=d.delivery_id WHERE d.recipient_member_id=? AND d.state='pending'`
		args := []any{actor.MemberID}
		if request.Kind == "live" {
			query += " AND d.delivery_id=?"
			args = append(args, request.DeliveryID)
		}
		query += " ORDER BY m.accepted_sequence,cs.sequence"
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		var selected []deliveryTransitionRow
		for rows.Next() {
			var item deliveryTransitionRow
			var channel string
			if err := rows.Scan(&item.id, &item.revision, &channel); err != nil {
				rows.Close()
				return err
			}
			if _, deleting := r.deletingChannels[channel]; !deleting {
				selected = append(selected, item)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(selected) == 0 {
			_, err := tx.ExecContext(ctx, "INSERT INTO delivery_input_start_keys(owner_session_id,idempotency_key,request_json) VALUES(?,?,?)", actor.SessionID, request.IdempotencyKey, string(canonical))
			return err
		}
		var project int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM delivery_inputs WHERE state='executing'").Scan(&project); err != nil {
			return err
		}
		if project >= r.limits.MaxExecutingDeliveriesPerProject {
			return ErrResourceLimit
		}
		if err := r.rates.chargeCommand(r.rateClock.Now(), actor.MemberID); err != nil {
			return err
		}
		id, err := r.generateID("inp")
		if err != nil {
			return err
		}
		now := r.now().UnixMicro()
		var generation int64
		if err := tx.QueryRowContext(ctx, "SELECT coalesce((SELECT pause_generation FROM managed_delivery_fences WHERE member_id=?),0)", actor.MemberID).Scan(&generation); err != nil {
			return err
		}
		supportJSON, err := json.Marshal(support)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_inputs(input_id,recipient_member_id,owner_session_id,kind,priority,state,delivery_count,pause_generation,created_at_us,native_support_json) VALUES(?,?,?,?,?,'executing',?,?,?,?)`, id, actor.MemberID, actor.SessionID, request.Kind, priority, len(selected), generation, now, string(supportJSON)); err != nil {
			return err
		}
		for index, item := range selected {
			if _, err := tx.ExecContext(ctx, "INSERT INTO delivery_input_deliveries(input_id,input_index,delivery_id) VALUES(?,?,?)", id, index+1, item.id); err != nil {
				return err
			}
			updated, err := tx.ExecContext(ctx, `UPDATE deliveries SET state='executing',revision=revision+1,current_input_id=?,executing_session_id=?,started_at_us=max(?,created_at_us),updated_at_us=max(?,updated_at_us),pending_reason_json=NULL WHERE delivery_id=? AND state='pending' AND revision=?`, id, actor.SessionID, now, now, item.id, item.revision)
			if err != nil {
				return err
			}
			if err := requireOneRow(updated); err != nil {
				return err
			}
			revision := item.revision + 1
			if err := r.appendEvent(ctx, tx, actor, "delivery.executing", "delivery", item.id, &revision, nil); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO delivery_input_start_keys(owner_session_id,idempotency_key,request_json,input_id) VALUES(?,?,?,?)", actor.SessionID, request.IdempotencyKey, string(canonical), id); err != nil {
			return err
		}
		input, err := loadInputTx(ctx, tx, id)
		result.Input = &input.DeliveryInput
		return err
	})
	if err == nil && committedError != nil {
		err = committedError
	}
	return result, err
}

func (r *Repository) ListDeliveryInputMessages(ctx context.Context, actor Actor, inputID string, afterIndex int64, limit int) (DeliveryInputPage, error) {
	if identity.Validate(inputID, "inp") != nil || afterIndex < 0 {
		return DeliveryInputPage{}, ErrInvalidRequest
	}
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	if limit < 1 || limit > maxHistoryLimit {
		return DeliveryInputPage{}, ErrInvalidRequest
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DeliveryInputPage{}, err
	}
	defer tx.Rollback()
	if err := r.authorizeInputActorTx(ctx, tx, actor); err != nil {
		return DeliveryInputPage{}, err
	}
	input, err := loadInputTx(ctx, tx, inputID)
	if err != nil {
		return DeliveryInputPage{}, err
	}
	if input.RecipientMemberID != actor.MemberID {
		return DeliveryInputPage{}, ErrForbidden
	}
	if input.OwnerSessionID != actor.SessionID {
		return DeliveryInputPage{}, ErrSessionFence
	}
	if input.State == "consumed" {
		return DeliveryInputPage{}, ErrInputConsumed
	}
	if input.State != "executing" {
		return DeliveryInputPage{}, ErrInputClosed
	}
	page := DeliveryInputPage{InputID: inputID, Messages: make([]DeliveryInputMessage, 0, limit)}
	rows, err := tx.QueryContext(ctx, `SELECT a.input_index,a.delivery_id,d.message_id FROM delivery_input_deliveries a JOIN deliveries d ON d.delivery_id=a.delivery_id WHERE a.input_id=? AND a.input_index>? ORDER BY a.input_index LIMIT ?`, inputID, afterIndex, limit+1)
	if err != nil {
		return DeliveryInputPage{}, err
	}
	type item struct {
		index             int64
		delivery, message string
	}
	var selected []item
	for rows.Next() {
		var value item
		if err := rows.Scan(&value.index, &value.delivery, &value.message); err != nil {
			rows.Close()
			return DeliveryInputPage{}, err
		}
		selected = append(selected, value)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return DeliveryInputPage{}, err
	}
	if err := rows.Close(); err != nil {
		return DeliveryInputPage{}, err
	}
	if len(selected) > limit {
		selected = selected[:limit]
		next := selected[len(selected)-1].index
		page.NextAfterIndex = &next
	}
	for _, item := range selected {
		message, err := loadMessage(ctx, tx, item.message)
		if err != nil {
			return DeliveryInputPage{}, err
		}
		names, err := loadInputNamesTx(ctx, tx, message)
		if err != nil {
			return DeliveryInputPage{}, err
		}
		page.Messages = append(page.Messages, DeliveryInputMessage{Index: item.index, DeliveryID: item.delivery, Message: message, Names: names})
	}
	return page, tx.Commit()
}

func loadInputNamesTx(ctx context.Context, tx *sql.Tx, message Message) (DeliveryInputNames, error) {
	names := DeliveryInputNames{Recipients: make(map[string]string, len(message.RecipientIDs))}
	if err := tx.QueryRowContext(ctx, "SELECT name FROM channels WHERE channel_id=?", message.ChannelID).Scan(&names.Channel); err != nil {
		return DeliveryInputNames{}, fmt.Errorf("load input channel name: %w", err)
	}
	memberName := func(id string) (string, error) {
		var name string
		if err := tx.QueryRowContext(ctx, "SELECT display_name FROM members WHERE member_id=?", id).Scan(&name); err != nil {
			return "", fmt.Errorf("load input member name: %w", err)
		}
		return name, nil
	}
	var err error
	if names.Sender, err = memberName(message.SenderMemberID); err != nil {
		return DeliveryInputNames{}, err
	}
	for _, id := range message.RecipientIDs {
		if names.Recipients[id], err = memberName(id); err != nil {
			return DeliveryInputNames{}, err
		}
	}
	return names, nil
}

func prepareInputFinish(request FinishDeliveryInputRequest) ([]byte, error) {
	if request.ExpectedRevision < 1 {
		return nil, ErrInvalidRequest
	}
	request.Reason = cloneReason(request.Reason)
	required := request.Outcome != "succeeded"
	if err := validateReason(request.Reason, required); err != nil {
		return nil, err
	}
	switch request.Outcome {
	case "succeeded":
		switch request.Boundary {
		case "accepted", "native_queue", "steered", "interrupted_and_accepted":
		default:
			return nil, ErrInvalidRequest
		}
	case "failed", "deferred":
		if request.Boundary != "no_input_effect" {
			return nil, ErrInvalidRequest
		}
	case "outcome_unknown":
		if request.Boundary != "unknown" {
			return nil, ErrInvalidRequest
		}
	default:
		return nil, ErrInvalidRequest
	}
	if request.NativeCorrelation != nil && !validBoundedText(*request.NativeCorrelation, maxAgentDiagnosticBytes, true) {
		return nil, ErrInvalidRequest
	}
	if p := request.PriorityResult; p != nil {
		switch p.Action {
		case "none", "steer", "interrupt":
		default:
			return nil, ErrInvalidRequest
		}
		switch p.Outcome {
		case "not_attempted", "applied", "not_applied", "unknown":
		default:
			return nil, ErrInvalidRequest
		}
		if err := validateReason(p.Reason, false); err != nil {
			return nil, err
		}
		if p.Action == "none" && p.Outcome != "not_attempted" {
			return nil, ErrInvalidRequest
		}
		if p.Outcome == "unknown" && (request.Outcome != "outcome_unknown" || request.Boundary != "unknown") {
			return nil, ErrInvalidRequest
		}
		if p.Action == "steer" && p.Outcome == "applied" && (request.Outcome != "succeeded" || request.Boundary != "steered") {
			return nil, ErrInvalidRequest
		}
		if p.Action == "interrupt" && p.Outcome == "applied" && request.Outcome == "succeeded" && request.Boundary != "interrupted_and_accepted" && request.Boundary != "native_queue" {
			return nil, ErrInvalidRequest
		}
	}
	if request.Boundary == "steered" && (request.PriorityResult == nil || request.PriorityResult.Action != "steer" || request.PriorityResult.Outcome != "applied") {
		return nil, ErrInvalidRequest
	}
	if request.Boundary == "interrupted_and_accepted" && (request.PriorityResult == nil || request.PriorityResult.Action != "interrupt" || request.PriorityResult.Outcome != "applied") {
		return nil, ErrInvalidRequest
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return canonicalJSONObject(encoded, maxDeliveryResultBytes, false)
}
func (r *Repository) FinishDeliveryInput(ctx context.Context, actor Actor, inputID string, request FinishDeliveryInputRequest) (FinishDeliveryInputResult, error) {
	if identity.Validate(inputID, "inp") != nil {
		return FinishDeliveryInputResult{}, ErrInvalidRequest
	}
	assertion, err := prepareInputFinish(request)
	if err != nil {
		return FinishDeliveryInputResult{}, err
	}
	// The stored canonical assertion is also the immutable normalized value
	// used for resolution; caller-owned pointers cannot alter a receipt.
	if err := json.Unmarshal(assertion, &request); err != nil {
		return FinishDeliveryInputResult{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var result FinishDeliveryInputResult
	err = r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeInputActorTx(ctx, tx, actor); err != nil {
			return err
		}
		input, err := loadInputTx(ctx, tx, inputID)
		if err != nil {
			return err
		}
		if input.RecipientMemberID != actor.MemberID {
			return ErrForbidden
		}
		if input.OwnerSessionID != actor.SessionID {
			return ErrSessionFence
		}
		if input.State == "consumed" {
			return ErrInputConsumed
		}
		// Replay precedes row ownership checks: a handback may already have a new owner.
		if len(input.Assertion) > 0 {
			if !bytes.Equal(input.Assertion, assertion) {
				return ErrIdempotencyConflict
			}
			result = FinishDeliveryInputResult{Input: input.DeliveryInput, Replayed: true}
			return nil
		}
		if input.State != "executing" {
			return ErrInputClosed
		}
		if input.Revision != request.ExpectedRevision {
			return ErrStaleRevision
		}
		if (input.Kind == "backlog" || input.Priority == "normal") && (request.Boundary == "steered" || request.Boundary == "interrupted_and_accepted" || (request.PriorityResult != nil && request.PriorityResult.Action != "none")) {
			return ErrInvalidRequest
		}
		if p := request.PriorityResult; p != nil && p.Outcome == "applied" && ((p.Action == "steer" && !input.NativeSupport.Steer) || (p.Action == "interrupt" && !input.NativeSupport.Interrupt)) {
			return ErrInvalidRequest
		}
		if request.Outcome == "succeeded" {
			proved := false
			switch request.Boundary {
			case "accepted":
				proved = input.NativeSupport.Start
			case "native_queue":
				proved = input.NativeSupport.Queue
			case "steered":
				proved = input.NativeSupport.Steer
			case "interrupted_and_accepted":
				proved = input.NativeSupport.Interrupt
			}
			if !proved {
				return fmt.Errorf("%w: receipt boundary was not supported at input admission", ErrInvalidRequest)
			}
		}
		if err := r.rates.chargeCommand(r.rateClock.Now(), actor.MemberID); err != nil {
			return err
		}
		var generation int64
		if err := tx.QueryRowContext(ctx, "SELECT coalesce((SELECT pause_generation FROM managed_delivery_fences WHERE member_id=?),0)", actor.MemberID).Scan(&generation); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.delivery_id,d.revision,d.state,d.current_input_id,m.channel_id FROM delivery_input_deliveries a JOIN deliveries d ON d.delivery_id=a.delivery_id JOIN messages m ON m.message_id=d.message_id WHERE a.input_id=? ORDER BY a.input_index`, inputID)
		if err != nil {
			return err
		}
		type row struct {
			id                           string
			revision                     int64
			state, currentInput, channel string
		}
		var selected []row
		for rows.Next() {
			var value row
			if err := rows.Scan(&value.id, &value.revision, &value.state, &value.currentInput, &value.channel); err != nil {
				rows.Close()
				return err
			}
			selected = append(selected, value)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(selected) != input.DeliveryCount {
			return ErrInvariant
		}
		receipt := InputReceipt{Outcome: request.Outcome, Boundary: request.Boundary, Reason: cloneReason(request.Reason), PriorityResult: request.PriorityResult, NativeCorrelation: request.NativeCorrelation, FinishedAt: r.now(), Deliveries: make([]InputDeliveryReceipt, 0, len(selected))}
		pending := 0
		now := r.now().UnixMicro()
		for _, row := range selected {
			if row.state != "executing" || row.currentInput != inputID {
				return ErrInvariant
			}
			state := DeliveryState(request.Outcome)
			why := cloneReason(request.Reason)
			if request.Outcome == "deferred" {
				state = DeliveryPending
				if generation != input.PauseGeneration {
					state = DeliveryFailed
					why = reason("superseded_by_pause", "Pause superseded this input; it was not requeued after Resume.")
				}
				if _, deleting := r.deletingChannels[row.channel]; deleting {
					state = DeliveryFailed
					why = reason("channel_deleting", "Channel deletion superseded this input.")
				}
			}
			var updated sql.Result
			if state == DeliveryPending {
				pending++
				data, _ := json.Marshal(why)
				var priorityJSON any
				if request.PriorityResult != nil {
					data, err := json.Marshal(request.PriorityResult)
					if err != nil {
						return err
					}
					priorityJSON = string(data)
				}
				updated, err = tx.ExecContext(ctx, `UPDATE deliveries SET state='pending',revision=revision+1,dispatch_mode='deferred',pending_reason_json=?,pending_priority_result_json=?,current_input_id=NULL,executing_session_id=NULL,started_at_us=NULL,updated_at_us=max(?,updated_at_us) WHERE delivery_id=? AND state='executing' AND current_input_id=?`, string(data), priorityJSON, now, row.id, inputID)
			} else {
				code, summary := request.Boundary, "Native input receipt committed."
				if why != nil {
					code, summary = why.Code, why.Summary
				}
				proof, _ := json.Marshal(receipt)
				updated, err = tx.ExecContext(ctx, `UPDATE deliveries SET state=?,revision=revision+1,pending_reason_json=NULL,updated_at_us=max(?,updated_at_us),terminal_at_us=max(?,started_at_us,created_at_us),terminal_code=?,terminal_summary=?,result_json=? WHERE delivery_id=? AND state='executing' AND current_input_id=?`, state, now, now, code, summary, string(proof), row.id, inputID)
			}
			if err != nil {
				return err
			}
			if err := requireOneRow(updated); err != nil {
				return err
			}
			revision := row.revision + 1
			if err := r.appendEvent(ctx, tx, actor, "delivery."+string(state), "delivery", row.id, &revision, nil); err != nil {
				return err
			}
			receipt.Deliveries = append(receipt.Deliveries, InputDeliveryReceipt{DeliveryID: row.id, State: state, Reason: why})
		}
		if request.Outcome == "deferred" && pending == 0 {
			receipt.Outcome = "failed"
			if len(receipt.Deliveries) > 0 {
				receipt.Reason = cloneReason(receipt.Deliveries[0].Reason)
			}
		}
		data, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		// Every terminal row retains the complete, identical native proof. This
		// update remains inside the same transaction as all row resolutions.
		if _, err := tx.ExecContext(ctx, `UPDATE deliveries SET result_json=? WHERE current_input_id=? AND state IN ('succeeded','failed','outcome_unknown')`, string(data), inputID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_inputs SET state='finished',revision=revision+1,original_assertion_json=?,receipt_json=? WHERE input_id=? AND state='executing' AND revision=?`, string(assertion), string(data), inputID, request.ExpectedRevision); err != nil {
			return err
		}
		loaded, err := loadInputTx(ctx, tx, inputID)
		result.Input = loaded.DeliveryInput
		return err
	})
	return result, err
}
