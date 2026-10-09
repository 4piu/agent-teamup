package manager

import "context"

// Recovery observes already-attempted creators; it never calls a runtime, even
// when the process died or no identity was captured before the crash.
func (manager *NativeManager) reconcileLaunchAttempts(ctx context.Context) error {
	launches, err := manager.store.ClaimWorkerLaunchRecovery(ctx)
	if err != nil {
		return err
	}
	for _, recovery := range launches {
		absent := recovery.Attempt.ProcessEvidence
		if absent != nil {
			if gone, err := manager.processObserver.Absent(*absent); err != nil || !gone {
				absent = nil
			}
		}
		if err := manager.store.FinishWorkerLaunch(ctx, recovery.Attempt.ID, recovery.Owner, absent); err != nil {
			return err
		}
	}
	reservations, err := manager.store.ClaimReservationRecovery(ctx)
	if err != nil {
		return err
	}
	for _, recovery := range reservations {
		r := recovery.Reservation
		code, summary := "state_unknown", "the manager stopped after launch was attempted; native process absence is unproved"
		absent := r.ProcessEvidence
		if absent != nil {
			gone, err := manager.processObserver.Absent(*absent)
			if err != nil || !gone {
				absent = nil
			}
		}
		if absent != nil {
			code, summary = "interrupted_before_create", "the exact attempted controller and owned process group are gone; no binding was created"
		}
		if err := manager.store.FinishReservation(ctx, r.CommandID, recovery.Attempt, code, summary, absent); err != nil {
			return err
		}
	}
	probes, err := manager.store.ListAttemptedProbes(ctx)
	if err != nil {
		return err
	}
	for _, p := range probes {
		absent := p.ProcessEvidence
		if absent != nil {
			gone, err := manager.processObserver.Absent(*absent)
			if err != nil || !gone {
				absent = nil
			}
		}
		if err := manager.store.FinishProbe(ctx, p.ID, absent); err != nil {
			return err
		}
	}
	return nil
}
