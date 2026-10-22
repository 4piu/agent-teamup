package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

const wakeReceiptDeadline = 10 * time.Second

var ErrWakeReportConflict = errors.New("wake report conflicts with the recorded terminal result")

type WakeReportRequest struct {
	ReportID string `json:"report_id"`
	WakeID   string `json:"wake_id"`
	Stage    string `json:"stage"`
	Reason   string `json:"reason"`
}

type WakeHealthNotice struct {
	MemberID    string `json:"member_id"`
	MemberLabel string `json:"member_label"`
	IncidentID  string `json:"incident_id"`
	State       string `json:"state"`
	Message     string `json:"message"`
}

func (r *Repository) prepareWakeCorrelationLocked(ctx context.Context, memberID, sessionID, kind string) (string, error) {
	var wakeID string
	var received sql.NullInt64
	err := r.store.DB().QueryRowContext(ctx, `SELECT wake_id,received_at_us FROM wake_correlations WHERE member_id=? AND session_id=? AND kind=? AND terminal_stage IS NULL AND received_at_us IS NULL`, memberID, sessionID, kind).Scan(&wakeID, &received)
	if err == nil && !received.Valid {
		return wakeID, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	wakeID, err = r.generateID("wke")
	if err != nil {
		return "", err
	}
	_, err = r.store.DB().ExecContext(ctx, `INSERT INTO wake_correlations(member_id,session_id,kind,wake_id) VALUES(?,?,?,?)`, memberID, sessionID, kind, wakeID)
	return wakeID, err
}

// armWakeCorrelationLocked starts the receipt lease once the live hub has
// admitted the hint to the subscriber queue. The row is deliberately created
// before admission; a rejected enqueue therefore never starts a health lease.
func (r *Repository) armWakeCorrelationLocked(ctx context.Context, memberID, sessionID, kind, wakeID string) {
	var armed sql.NullInt64
	if err := r.store.DB().QueryRowContext(ctx, `SELECT armed_at_us FROM wake_correlations WHERE member_id=? AND session_id=? AND kind=? AND wake_id=?`, memberID, sessionID, kind, wakeID).Scan(&armed); err != nil {
		return
	}
	at := r.clock.Now().UTC()
	if armed.Valid {
		at = time.UnixMicro(armed.Int64)
	} else if _, err := r.store.DB().ExecContext(ctx, `UPDATE wake_correlations SET armed_at_us=? WHERE member_id=? AND session_id=? AND kind=? AND wake_id=? AND armed_at_us IS NULL`, at.UnixMicro(), memberID, sessionID, kind, wakeID); err != nil {
		return
	}
	key := sessionID + ":" + kind
	if r.wakeLeaseTimers[key] != nil {
		return
	}
	delay := at.Add(wakeReceiptDeadline).Sub(r.clock.Now().UTC())
	if delay < 0 {
		delay = 0
	}
	r.wakeLeaseTimers[key] = r.wakeLeaseAfter(delay, func() { r.expireWakeLease(memberID, sessionID, kind, wakeID) })
}

func (r *Repository) expireWakeLease(memberID, sessionID, kind, wakeID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.wakeLeaseTimers, sessionID+":"+kind)
	var received sql.NullInt64
	if err := r.store.DB().QueryRow(`SELECT c.received_at_us FROM wake_correlations c JOIN agent_members a ON a.member_id=c.member_id AND a.current_session_id=c.session_id WHERE c.member_id=? AND c.session_id=? AND c.kind=? AND c.wake_id=? AND c.armed_at_us IS NOT NULL`, memberID, sessionID, kind, wakeID).Scan(&received); err != nil || received.Valid {
		return
	}
	_ = r.openWakeIncidentLocked(context.Background(), memberID, sessionID, "stalled", "pump_stalled")
}

func validWakeReason(value string) bool {
	switch value {
	case "native_accepted", "native_refused", "native_not_executed", "native_result_unknown", "pump_stalled":
		return true
	default:
		return false
	}
}

func (r *Repository) ReportWake(ctx context.Context, credential session.Credential, request WakeReportRequest) error {
	if identity.Validate(request.ReportID, "wrp") != nil || identity.Validate(request.WakeID, "wke") != nil || !validWakeReason(request.Reason) {
		return fmt.Errorf("%w: invalid wake report", ErrInvalidRequest)
	}
	switch request.Stage {
	case "received", "succeeded", "failed", "uncertain":
	default:
		return fmt.Errorf("%w: invalid wake report stage", ErrInvalidRequest)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot, err := r.sessions.Authenticate(credential)
	if err != nil {
		return err
	}
	if snapshot.Role != session.RoleAgent {
		return ErrForbidden
	}
	var current string
	if err = r.store.DB().QueryRowContext(ctx, `SELECT current_session_id FROM agent_members WHERE member_id=?`, snapshot.ActingMemberID).Scan(&current); err != nil || current != snapshot.ID {
		return ErrSessionFence
	}
	var kind string
	var targetArmed sql.NullInt64
	var existing sql.NullString
	if err = r.store.DB().QueryRowContext(ctx, `SELECT kind,armed_at_us,terminal_stage FROM wake_correlations WHERE member_id=? AND session_id=? AND wake_id=?`, snapshot.ActingMemberID, snapshot.ID, request.WakeID).Scan(&kind, &targetArmed, &existing); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionFence
		}
		return err
	}
	var replayWake, replayStage, replayReason string
	err = r.store.DB().QueryRowContext(ctx, `SELECT wake_id,stage,reason FROM wake_report_replays WHERE report_id=?`, request.ReportID).Scan(&replayWake, &replayStage, &replayReason)
	if err == nil {
		if replayWake == request.WakeID && replayStage == request.Stage && replayReason == request.Reason {
			return nil
		}
		return ErrIdempotencyConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if request.Stage != "received" && existing.Valid && existing.String != request.Stage {
		return ErrWakeReportConflict
	}
	tx, err := r.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := r.clock.Now().UTC().UnixMicro()
	if _, err = tx.ExecContext(ctx, `INSERT INTO wake_report_replays(report_id,member_id,session_id,wake_id,stage,reason,created_at_us) VALUES(?,?,?,?,?,?,?)`, request.ReportID, snapshot.ActingMemberID, snapshot.ID, request.WakeID, request.Stage, request.Reason, now); err != nil {
		return err
	}
	if request.Stage == "received" {
		if targetArmed.Valid {
			_, err = tx.ExecContext(ctx, `UPDATE wake_correlations SET received_at_us=COALESCE(received_at_us,?) WHERE member_id=? AND session_id=? AND kind=? AND armed_at_us<=?`, now, snapshot.ActingMemberID, snapshot.ID, kind, targetArmed.Int64)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE wake_correlations SET received_at_us=COALESCE(received_at_us,?) WHERE member_id=? AND session_id=? AND wake_id=?`, now, snapshot.ActingMemberID, snapshot.ID, request.WakeID)
		}
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE wake_correlations SET terminal_stage=?,terminal_reason=? WHERE member_id=? AND session_id=? AND wake_id=?`, request.Stage, request.Reason, snapshot.ActingMemberID, snapshot.ID, request.WakeID)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, candidate := range []string{"normal", "priority"} {
		var active int
		if queryErr := r.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM wake_correlations WHERE member_id=? AND session_id=? AND kind=? AND armed_at_us IS NOT NULL AND received_at_us IS NULL AND terminal_stage IS NULL`, snapshot.ActingMemberID, snapshot.ID, candidate).Scan(&active); queryErr == nil && active == 0 {
			r.stopWakeLeaseLocked(snapshot.ID, candidate)
		}
	}
	if request.Stage == "failed" || request.Stage == "uncertain" {
		return r.openWakeIncidentLocked(ctx, snapshot.ActingMemberID, snapshot.ID, request.Stage, request.Reason)
	}
	if request.Stage == "succeeded" {
		return r.clearWakeIncidentLocked(ctx, snapshot.ActingMemberID)
	}
	return nil
}

func (r *Repository) stopWakeLeaseLocked(sessionID, kind string) {
	key := sessionID + ":" + kind
	if timer := r.wakeLeaseTimers[key]; timer != nil {
		timer.Stop()
		delete(r.wakeLeaseTimers, key)
	}
}

func (r *Repository) openWakeIncidentLocked(ctx context.Context, memberID, sessionID, state, reason string) error {
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		now := r.now().UnixMicro()
		var incident string
		err := tx.QueryRowContext(ctx, `SELECT incident_id FROM wake_health WHERE member_id=?`, memberID).Scan(&incident)
		if errors.Is(err, sql.ErrNoRows) {
			incident, err = r.generateID("inc")
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO wake_health VALUES(?,?,?,?,?,?,?)`, memberID, state, incident, reason, now, now, sessionID); err != nil {
				return err
			}
			return r.createWakeNoticesTx(ctx, tx, memberID, incident, state, now)
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE wake_health SET state=?,reason=?,updated_at_us=? WHERE member_id=?`, state, reason, now, memberID)
		return err
	})
	if err != nil {
		return err
	}
	r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	return nil
}

func (r *Repository) clearWakeIncidentLocked(ctx context.Context, memberID string) error {
	var present int
	if err := r.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM wake_health WHERE member_id=?`, memberID).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		return nil
	}
	if err := r.withWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM wake_health WHERE member_id=?`, memberID)
		return err
	}); err != nil {
		return err
	}
	r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
	return nil
}

func (r *Repository) createWakeNoticesTx(ctx context.Context, tx *sql.Tx, memberID, incident, state string, now int64) error {
	var label string
	if err := tx.QueryRowContext(ctx, `SELECT display_name FROM members WHERE member_id=?`, memberID).Scan(&label); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT member_id FROM members WHERE kind='human' AND status='active'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var humans []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return err
		}
		humans = append(humans, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for _, human := range humans {
		noticeID, e := r.generateID("ntc")
		if e != nil {
			return e
		}
		if e = r.appendEvent(ctx, tx, Actor{}, "notice.created", "notice", noticeID, nil, nil); e != nil {
			return e
		}
		var sequence int64
		if e = tx.QueryRowContext(ctx, `SELECT sequence FROM durable_events WHERE affected_entity_type='notice' AND affected_entity_id=?`, noticeID).Scan(&sequence); e != nil {
			return e
		}
		body, _ := json.Marshal(WakeHealthNotice{memberID, label, incident, state, "Wake-ups aren't reaching this conversation. Reconnect it in its app."})
		_, e = tx.ExecContext(ctx, `INSERT INTO mailbox_notices(notice_id,owner_member_id,sequence,kind,identity_key,body_json,state,created_at_us) VALUES(?,?,?,'wake_health',?,?,'unread',?)`, noticeID, human, sequence, "wake_health:"+incident+":"+human, string(body), now)
		if e != nil {
			return e
		}
		r.queueBatchLocked(human)
	}
	return nil
}
