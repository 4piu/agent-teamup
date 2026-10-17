package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// WorkHoldClient records the manager's ownership episodes in the core. An
// open hold keeps an otherwise idle server up while this manager may own a
// native process; the core never decides when one ends.
type WorkHoldClient interface {
	OpenWorkHold(context.Context, string) (teamup.WorkHold, bool, error)
	ReleaseWorkHold(context.Context, string) (teamup.WorkHold, error)
	ListOpenWorkHolds(context.Context) ([]teamup.WorkHold, error)
}

// workHolds serializes acquisition transfers against the release sweep, so a
// sweep never sees an acquisition hold between its PUT and the store commit
// that first refers to it.
type workHolds struct {
	mu     sync.Mutex
	client WorkHoldClient
}

const (
	holdPrefixReservation = "res:"
	holdPrefixProbe       = "probe:"
	holdPrefixLaunch      = "launch:"
	holdPrefixAcquisition = "acq:"
)

func reservationHoldID(commandID string) string { return holdPrefixReservation + commandID }
func probeHoldID(probeID string) string         { return holdPrefixProbe + probeID }
func launchHoldID(attemptID string) string      { return holdPrefixLaunch + attemptID }

// acquisitionHoldID is the canonical wire form: an acquisition ID contains a
// '/', so it is hashed.
func acquisitionHoldID(acquisitionID string) string {
	sum := sha256.Sum256([]byte(acquisitionID))
	return holdPrefixAcquisition + hex.EncodeToString(sum[:])
}

func (manager *NativeManager) holdClient() WorkHoldClient {
	if manager.holds == nil {
		return nil
	}
	return manager.holds.client
}

// openHold opens one episode's hold. Only a 2xx is launch authority; a
// released hold or any failure refuses the effect. Without a client (unit
// tests that build no core) there is nothing to hold.
func (manager *NativeManager) openHold(ctx context.Context, holdID string) error {
	client := manager.holdClient()
	if client == nil {
		return nil
	}
	if _, _, err := client.OpenWorkHold(ctx, holdID); err != nil {
		return fmt.Errorf("open work hold %s: %w", holdID, err)
	}
	return nil
}

// transferToAcquisition opens the successor acquisition's hold and commits
// the store transfer under the sweep lock: the hold always exists before the
// first store reference to the acquisition.
func (manager *NativeManager) transferToAcquisition(ctx context.Context, acquisitionID string, commit func() error) error {
	if manager.holds == nil || manager.holds.client == nil {
		return commit()
	}
	manager.holds.mu.Lock()
	defer manager.holds.mu.Unlock()
	if err := manager.openHold(ctx, acquisitionHoldID(acquisitionID)); err != nil {
		return err
	}
	return commit()
}

// createSpawn and createEnroll consume a reservation into its first
// acquisition, so the acquisition's hold is opened first.
func (manager *NativeManager) createSpawn(ctx context.Context, request store.SpawnRequest) (binding store.Binding, journal store.Journal, replay bool, err error) {
	commit := func() error {
		binding, journal, replay, err = manager.store.CreateSpawn(ctx, request)
		return err
	}
	if request.ReservedBindingID == "" {
		_ = commit()
		return
	}
	acquisition := store.AcquisitionID(store.Journal{CommandID: request.CommandID})
	if holdErr := manager.transferToAcquisition(ctx, acquisition, commit); holdErr != nil && err == nil {
		err = holdErr
	}
	return
}

func (manager *NativeManager) createEnroll(ctx context.Context, request store.EnrollRequest) (binding store.Binding, journal store.Journal, replay bool, err error) {
	commit := func() error {
		binding, journal, replay, err = manager.store.CreateEnroll(ctx, request)
		return err
	}
	if request.ReservedBindingID == "" {
		_ = commit()
		return
	}
	acquisition := store.AcquisitionID(store.Journal{CommandID: request.CommandID})
	if holdErr := manager.transferToAcquisition(ctx, acquisition, commit); holdErr != nil && err == nil {
		err = holdErr
	}
	return
}

// notStartedBecause marks a launch refused before any process start.
func notStartedBecause(err error) error {
	return nativeprocess.WrapLaunchError(err, false, nativeprocess.Identity{})
}

// sweepWorkHolds releases every open hold whose episode the store proves
// settled, and keeps everything else, including holds with no recognizable
// local record. It runs after settlements, during recovery and at startup.
func (manager *NativeManager) sweepWorkHolds(ctx context.Context) error {
	if manager.holds == nil || manager.holds.client == nil {
		return nil
	}
	manager.holds.mu.Lock()
	open, err := manager.holds.client.ListOpenWorkHolds(ctx)
	if err != nil {
		manager.holds.mu.Unlock()
		return err
	}
	referenced, err := manager.store.ReferencedAcquisitionIDs(ctx)
	if err != nil {
		manager.holds.mu.Unlock()
		return err
	}
	recognized, err := manager.store.RecognizedAcquisitionIDs(ctx)
	if err != nil {
		manager.holds.mu.Unlock()
		return err
	}
	acquisitions := acquisitionHolds{recognized: map[string]bool{}, referenced: map[string]bool{}}
	for acquisition := range recognized {
		acquisitions.recognized[acquisitionHoldID(acquisition)] = true
	}
	for acquisition := range referenced {
		acquisitions.referenced[acquisitionHoldID(acquisition)] = true
	}
	var settled []string
	for _, hold := range open {
		done, err := manager.holdSettled(ctx, hold.HoldID, acquisitions)
		if err != nil {
			manager.holds.mu.Unlock()
			return err
		}
		if done {
			settled = append(settled, hold.HoldID)
		}
	}
	manager.holds.mu.Unlock()
	var releaseErr error
	for _, holdID := range settled {
		if _, err := manager.holds.client.ReleaseWorkHold(ctx, holdID); err != nil {
			releaseErr = errors.Join(releaseErr, fmt.Errorf("release work hold %s: %w", holdID, err))
		}
	}
	return releaseErr
}

// acquisitionHolds maps acquisition hold IDs to their local evidence.
type acquisitionHolds struct {
	recognized map[string]bool // some journal produced this acquisition
	referenced map[string]bool // something still refers to it
}

// holdSettled reads the episode's own store record. Only a proven settlement
// or a completed transfer releases; a missing record never does.
func (manager *NativeManager) holdSettled(ctx context.Context, holdID string, acquisitions acquisitionHolds) (bool, error) {
	switch {
	case strings.HasPrefix(holdID, holdPrefixReservation):
		commandID := strings.TrimPrefix(holdID, holdPrefixReservation)
		reservation, found, err := manager.store.BindingReservation(ctx, commandID)
		if err != nil {
			return false, err
		}
		if !found && strings.HasPrefix(commandID, "cmd_manager_recovery_") {
			// An automatic recovery's reservation hold ends with its journal:
			// the acquisition or launch holds cover any process it started.
			journal, journalFound, err := manager.store.Journal(ctx, commandID)
			return journalFound && journal.Terminal != "", err
		}
		if !found {
			return false, nil
		}
		// failed is reached only by a never-started or verified-absent
		// outcome; consumed transferred to an acquisition held first.
		return reservation.State == "failed" || reservation.State == "consumed", nil
	case strings.HasPrefix(holdID, holdPrefixProbe):
		probe, err := manager.store.ProbeAttempt(ctx, strings.TrimPrefix(holdID, holdPrefixProbe))
		if err != nil {
			return false, nil // An unknown probe stays held.
		}
		return probe.State == "closed", nil
	case strings.HasPrefix(holdID, holdPrefixLaunch):
		attempt, found, err := manager.store.WorkerLaunchAttempt(ctx, strings.TrimPrefix(holdID, holdPrefixLaunch))
		if err != nil || !found {
			return false, err
		}
		return attempt.State == "closed" || attempt.State == "transferred", nil
	case strings.HasPrefix(holdID, holdPrefixControl):
		// A removal's hold ends only once its result is reported; an unknown
		// control stays held.
		// An upgrade revision has its own hold, ctl:<control>:r<n>; an older
		// revision's hold is settled once a newer revision exists.
		controlID, _, _ := strings.Cut(strings.TrimPrefix(holdID, holdPrefixControl), ":")
		control, found, err := manager.store.BindingControl(ctx, controlID)
		if err != nil || !found {
			return false, err
		}
		if control.HoldID != holdID {
			return true, nil
		}
		if manager.decisionOwed(control) {
			return false, nil // the core has not acknowledged the cancel yet
		}
		return control.State == "reported" || control.State == "released", nil
	case strings.HasPrefix(holdID, holdPrefixInspection):
		// An inspection's hold ends once its attempt closed; an unknown or
		// unresolved one stays held.
		attempt, found, err := manager.store.Inspection(ctx, strings.TrimPrefix(holdID, holdPrefixInspection))
		if err != nil || !found {
			return false, err
		}
		return attempt.State == "closed", nil
	case strings.HasPrefix(holdID, holdPrefixLate):
		// A late stop's hold ends once its exact stop is proved.
		return manager.store.ResourceProved(ctx, strings.TrimPrefix(holdID, holdPrefixLate), store.ActionStop)
	case strings.HasPrefix(holdID, holdPrefixAcquisition):
		// Settled only when a local journal produced this acquisition and no
		// store reference remains: no live process, no pending claim or
		// release, no managed owner, no active journal. An acquisition no
		// journal produced is unknown here and stays held.
		return acquisitions.recognized[holdID] && !acquisitions.referenced[holdID], nil
	}
	return false, nil
}

// restoreWorkHolds re-opens the hold of every unsettled episode before any
// effect at startup. It covers a crash between a write-ahead row and its PUT.
func (manager *NativeManager) restoreWorkHolds(ctx context.Context) error {
	if manager.holdClient() == nil {
		return nil
	}
	reservations, err := manager.store.ListUnsettledReservations(ctx)
	if err != nil {
		return err
	}
	for _, reservation := range reservations {
		if err := manager.openHold(ctx, reservationHoldID(reservation.CommandID)); err != nil {
			return err
		}
	}
	// A recovery journal commits before its reservation hold is opened, and
	// the core's authority registration names that hold. A crash between the
	// two leaves a journal with no hold, so the hold is reopened here, before
	// any registration or effect, unless the journal already proves it settled.
	recoveries, err := manager.store.ListUnfinishedRecoveryJournals(ctx)
	if err != nil {
		return err
	}
	for _, commandID := range recoveries {
		holdID := reservationHoldID(commandID)
		settled, err := manager.holdSettled(ctx, holdID, acquisitionHolds{})
		if err != nil {
			return err
		}
		if settled {
			continue
		}
		if err := manager.openHold(ctx, holdID); err != nil {
			return err
		}
	}
	probes, err := manager.store.ListUnsettledProbes(ctx)
	if err != nil {
		return err
	}
	for _, probe := range probes {
		if err := manager.openHold(ctx, probeHoldID(probe.ID)); err != nil {
			return err
		}
	}
	attempts, err := manager.store.ListWorkerLaunchAttempts(ctx)
	if err != nil {
		return err
	}
	for _, attempt := range attempts {
		if err := manager.openHold(ctx, launchHoldID(attempt.ID)); err != nil {
			return err
		}
	}
	controls, err := manager.store.OpenBindingControls(ctx)
	if err != nil {
		return err
	}
	for _, control := range controls {
		// A reported control's hold may already be released (a tombstone);
		// it is only ever released again, never reopened.
		if control.State == "reported" {
			continue
		}
		if err := manager.openHold(ctx, control.HoldID); err != nil {
			return err
		}
	}
	referenced, err := manager.store.ReferencedAcquisitionIDs(ctx)
	if err != nil {
		return err
	}
	for acquisition := range referenced {
		// A still-referenced acquisition needs its hold. A released hold is
		// not authority: recovery stops rather than run without one.
		if err := manager.openHold(ctx, acquisitionHoldID(acquisition)); err != nil {
			return err
		}
	}
	return nil
}

// sweepQuietly is for settlement sites, whose own result must not change.
// A failed sweep leaves holds open, which only delays the idle shutdown; the
// next sweep retries.
func (manager *NativeManager) sweepQuietly() {
	if manager.holdClient() == nil {
		return
	}
	ctx, cancel := persistenceContext(context.Background())
	defer cancel()
	_ = manager.sweepWorkHolds(ctx)
}
