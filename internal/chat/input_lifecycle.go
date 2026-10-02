package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// closeResolvedInputsTx commits the session-loss outcome for the entire input
// in the same transaction as its row transitions. Pending backlog is untouched.
func (r *Repository) closeResolvedInputsTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT i.input_id FROM delivery_inputs i WHERE i.state='executing' AND EXISTS(
 SELECT 1 FROM delivery_input_deliveries a JOIN deliveries d ON d.delivery_id=a.delivery_id WHERE a.input_id=i.input_id AND d.state<>'executing')`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		input, err := loadInputTx(ctx, tx, id)
		if err != nil {
			return err
		}
		receipt := InputReceipt{Outcome: "outcome_unknown", Boundary: "unknown", FinishedAt: r.now(), Deliveries: make([]InputDeliveryReceipt, 0, input.DeliveryCount)}
		rows, err := tx.QueryContext(ctx, `SELECT d.delivery_id,d.state,d.terminal_code,d.terminal_summary FROM delivery_input_deliveries a JOIN deliveries d ON d.delivery_id=a.delivery_id WHERE a.input_id=? ORDER BY a.input_index`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item InputDeliveryReceipt
			var code, summary string
			if err := rows.Scan(&item.DeliveryID, &item.State, &code, &summary); err != nil {
				rows.Close()
				return err
			}
			if item.State != DeliveryOutcomeUnknown {
				rows.Close()
				return fmt.Errorf("%w: partial session loss input", ErrInvariant)
			}
			item.Reason = reason(code, summary)
			if receipt.Reason == nil {
				receipt.Reason = cloneReason(item.Reason)
			}
			receipt.Deliveries = append(receipt.Deliveries, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		data, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE delivery_inputs SET state='finished',revision=revision+1,receipt_json=? WHERE input_id=? AND state='executing'", string(data), id); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) purgeChannelInputsTx(ctx context.Context, tx *sql.Tx, channelID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT i.input_id,i.state FROM delivery_inputs i JOIN delivery_input_deliveries a ON a.input_id=i.input_id JOIN deliveries d ON d.delivery_id=a.delivery_id JOIN messages m ON m.message_id=d.message_id WHERE m.channel_id=?`, channelID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			rows.Close()
			return err
		}
		if state == "executing" {
			rows.Close()
			return ErrChannelBusy
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM delivery_input_deliveries WHERE input_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE delivery_input_start_keys SET consumed=1,request_json=NULL WHERE input_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_inputs SET state='consumed',kind=NULL,priority=NULL,delivery_count=NULL,pause_generation=NULL,created_at_us=NULL,native_support_json=NULL,original_assertion_json=NULL,receipt_json=NULL WHERE input_id=?`, id); err != nil {
			return err
		}
	}
	return nil
}
