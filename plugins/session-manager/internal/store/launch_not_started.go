package store

import (
	"context"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// These paths accept only a runtime's typed exec-boundary proof, never a
// missing handle, cancelled context or arbitrary startup error. Recovery
// capabilities cannot manufacture new launch evidence.
func (s *Store) FinishWorkerLaunchNotStarted(ctx context.Context, id string, owner ReservationAttempt, proof error) error {
	if owner.recovery || !nativeprocess.NeverStarted(proof) {
		return ErrPhase
	}
	result, err := s.db.ExecContext(ctx, `UPDATE worker_launch_attempts SET state='closed',no_process_started=1 WHERE attempt_id=? AND owner_nonce=? AND state='attempted' AND process_evidence IS NULL`, id, owner.nonce)
	return requireLaunchUpdate(result, err)
}

func (s *Store) FinishReservationNotStarted(ctx context.Context, commandID string, owner ReservationAttempt, proof error, code, summary string) error {
	if owner.recovery || !nativeprocess.NeverStarted(proof) || !validText(code, 128) || !validText(summary, 1024) {
		return ErrPhase
	}
	result, err := s.db.ExecContext(ctx, `UPDATE binding_reservations SET state='failed',no_process_started=1,terminal_code=?,terminal_summary=?,report_pending=1,updated_at=? WHERE command_id=? AND attempt_nonce=? AND state='launch_attempted' AND process_evidence IS NULL`, code, summary, time.Now().UTC().Format(time.RFC3339Nano), commandID, owner.nonce)
	return requireAttemptChange(result, err)
}

func (s *Store) FinishProbeNotStarted(ctx context.Context, id string, proof error) error {
	if !nativeprocess.NeverStarted(proof) {
		return ErrPhase
	}
	result, err := s.db.ExecContext(ctx, `UPDATE probe_attempts SET state='closed',no_process_started=1,updated_at=? WHERE probe_id=? AND state='attempted' AND process_evidence IS NULL`, time.Now().UTC().Format(time.RFC3339Nano), id)
	return requireLaunchUpdate(result, err)
}
