package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// holdPrefixLate names the hold of a late handle that no open obligation
// covers: its stop is new work and takes a new hold through normal
// admission, never a closed control's hold.
const holdPrefixLate = "late:"

func lateHoldID(resourceID string) string { return holdPrefixLate + resourceID }

// processResourceKey is a recorded process identity's cleanup resource
// identity; equal identities share one resource across obligations.
func processResourceKey(identity nativeprocess.Identity) (string, error) {
	encoded, err := json.Marshal(identity)
	return string(encoded), err
}

// stopProcessResource stops one exact recorded process through the shared
// cleanup coordinator: the effect is reserved first, so at most one stop of
// the resource is in flight; when another obligation holds that reservation,
// only an observation runs, and the item stays pending until a proof exists.
// A stop that proves nothing ends failed, never uncertain: Terminate
// re-verifies the exact identity before every signal, so a retry cannot
// reach another process and stopping again has no further effect.
func (manager *NativeManager) stopProcessResource(ctx context.Context, resourceID string, identity nativeprocess.Identity) error {
	return manager.stopProcessResourceWith(ctx, resourceID, identity, nil)
}

// stopProcessResourceWith is stopProcessResource with a shutdown that runs
// only while this caller holds the stop reservation, such as an inspection
// controller's Close, which may signal its process.
func (manager *NativeManager) stopProcessResourceWith(ctx context.Context, resourceID string, identity nativeprocess.Identity, before func()) error {
	if proved, err := manager.store.ResourceProved(ctx, resourceID, store.ActionStop); err != nil || proved {
		return err
	}
	attempt, err := manager.store.BeginAttempt(ctx, resourceID, store.ActionStop, "effect")
	if errors.Is(err, store.ErrEffectReserved) {
		return manager.observeProcessResource(ctx, resourceID, identity)
	}
	if err != nil {
		return err
	}
	if before != nil {
		before()
	}
	stopErr := manager.terminateRecorded(identity)
	evidence := processEvidence(identity, stopErr)
	if stopErr == nil {
		return manager.store.FinishAttempt(ctx, attempt.ID, "succeeded", true, evidence)
	}
	return errors.Join(stopErr, manager.store.FinishAttempt(ctx, attempt.ID, "failed", false, evidence))
}

// observeProcessResource proves a process absent without signalling it.
func (manager *NativeManager) observeProcessResource(ctx context.Context, resourceID string, identity nativeprocess.Identity) error {
	attempt, err := manager.store.BeginAttempt(ctx, resourceID, store.ActionStop, "observation")
	if err != nil {
		return err
	}
	absent, observeErr := manager.processObserver.Absent(identity)
	if observeErr == nil && absent {
		return manager.store.FinishAttempt(ctx, attempt.ID, "succeeded", true, processEvidence(identity, nil))
	}
	if observeErr == nil {
		observeErr = errors.New("the process is still running")
	}
	return errors.Join(pending("a stop of this process is in flight or uncertain; observing: "+observeErr.Error()),
		manager.store.FinishAttempt(ctx, attempt.ID, "failed", false, processEvidence(identity, observeErr)))
}

func processEvidence(identity nativeprocess.Identity, failure error) json.RawMessage {
	evidence := map[string]any{"identity": identity, "absent": failure == nil}
	if failure != nil {
		evidence["error"] = failure.Error()
	}
	encoded, _ := json.Marshal(evidence)
	return encoded
}

// linkAndStopProcess links an exact recorded process to an obligation
// revision and stops it through the coordinator; stopped reports a proof. A
// link the operator closed (D9) is skipped: the resource keeps its fence and
// the process is not proved stopped.
func (manager *NativeManager) linkAndStopProcess(ctx context.Context, control store.BindingControl, identity nativeprocess.Identity, closed map[string]bool) (stopped bool, err error) {
	key, err := processResourceKey(identity)
	if err != nil {
		return false, err
	}
	if closed[store.ResourceProcess+":"+key] {
		return false, nil
	}
	resourceID, err := manager.store.LinkResource(ctx, control.ControlID, control.Revision, store.ResourceProcess, key, store.ActionStop)
	if err != nil {
		return false, err
	}
	return true, manager.stopProcessResource(ctx, resourceID, identity)
}

// stopLinkedProcesses stops every process an obligation revision still
// waits for, such as a late handle linked by RegisterLateCreator.
func (manager *NativeManager) stopLinkedProcesses(ctx context.Context, control store.BindingControl) error {
	links, err := manager.store.ObligationLinks(ctx, control.ControlID, control.Revision)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Kind != store.ResourceProcess || link.Disposition != "pending" {
			continue
		}
		var identity nativeprocess.Identity
		if err := json.Unmarshal([]byte(link.Identity), &identity); err != nil {
			return err
		}
		if err := manager.stopProcessResource(ctx, link.ResourceID, identity); err != nil {
			return err
		}
	}
	return nil
}

// stopLateResource stops a late handle no open obligation covers. The stop
// is new work: it opens its own hold first (refused while the server
// drains), and the hold is released only after the proof.
func (manager *NativeManager) stopLateResource(ctx context.Context, late store.LateResource, before func()) error {
	if late.Kind != store.ResourceProcess || late.Action != store.ActionStop {
		return nil // only process stops exist as late handles today
	}
	var identity nativeprocess.Identity
	if err := json.Unmarshal([]byte(late.Identity), &identity); err != nil {
		return err
	}
	if err := manager.openHold(ctx, lateHoldID(late.ResourceID)); err != nil {
		return err
	}
	if err := manager.stopProcessResourceWith(ctx, late.ResourceID, identity, before); err != nil {
		return err
	}
	if client := manager.holdClient(); client != nil {
		if _, err := client.ReleaseWorkHold(ctx, lateHoldID(late.ResourceID)); err != nil {
			return fmt.Errorf("release late stop hold: %w", err)
		}
	}
	return nil
}

// runLateStops retries every unproved late handle; it is the durable retry
// source across passes and restarts.
func (manager *NativeManager) runLateStops(ctx context.Context) error {
	late, err := manager.store.UnprovedLateResources(ctx)
	if err != nil {
		return err
	}
	var joined error
	for _, item := range late {
		if err := manager.stopLateResource(ctx, item, nil); err != nil && !errors.Is(err, errRemovalPending) {
			joined = errors.Join(joined, fmt.Errorf("late stop %s: %w", item.ResourceID, err))
		}
	}
	return joined
}

// proveAbandon resolves only what the abandoned command created: its
// captured flight, its launch attempts and reservations, and the process it
// recorded. It never retires the binding, closes its controller or touches
// another command's process.
func (manager *NativeManager) proveAbandon(ctx context.Context, control store.BindingControl) (RemovalResult, error) {
	manager.cancelCaptured(ctx, control)
	closed, err := manager.closedCreators(ctx, control)
	if err != nil {
		return RemovalResult{}, err
	}
	target := control.TargetCommandID
	var binding store.Binding
	known := false
	if control.BindingID != "" {
		binding, err = manager.store.Get(ctx, control.BindingID)
		known = err == nil
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return RemovalResult{}, err
		}
	}
	processCreated := false
	if known {
		record, recorded, err := manager.store.NativeProcess(ctx, binding.ID)
		if err != nil {
			return RemovalResult{}, err
		}
		if recorded && record.CommandID == target {
			processCreated = true
			if !record.Exited {
				if stopped, err := manager.linkAndStopProcess(ctx, control, record.Identity, closed); err != nil {
					return RemovalResult{}, err
				} else if stopped {
					if err := manager.store.MarkNativeProcessExited(ctx, binding.ID, record.AcquisitionID); err != nil {
						return RemovalResult{}, err
					}
				}
			}
		}
	}
	links, err := manager.store.ObligationLinks(ctx, control.ControlID, control.Revision)
	if err != nil {
		return RemovalResult{}, err
	}
	creators := 0
	for _, link := range links {
		switch link.Kind {
		case store.ResourceLaunchAttempt:
			creators++
			attempt, found, err := manager.store.WorkerLaunchAttempt(ctx, link.Identity)
			if err != nil {
				return RemovalResult{}, err
			}
			processCreated = processCreated || (found && attempt.ProcessEvidence != nil)
			if link.Disposition != "pending" || !found {
				continue
			}
			switch attempt.State {
			case "attempted":
				return RemovalResult{}, pending("a launch attempt is still owned by the abandoned operation")
			case "unresolved":
				if attempt.ProcessEvidence == nil {
					return RemovalResult{}, pending("launch attempt " + attempt.ID + " has no recorded process identity")
				}
				// A process the operator closed (D9) keeps its creator unsettled.
				if stopped, err := manager.linkAndStopProcess(ctx, control, *attempt.ProcessEvidence, closed); err != nil {
					return RemovalResult{}, err
				} else if stopped {
					if err := manager.store.SettleUnresolvedLaunch(ctx, attempt.ID, *attempt.ProcessEvidence); err != nil {
						return RemovalResult{}, err
					}
				}
			}
		case store.ResourceReservation:
			creators++
			reservation, found, err := manager.store.BindingReservation(ctx, link.Identity)
			if err != nil {
				return RemovalResult{}, err
			}
			processCreated = processCreated || (found && reservation.ProcessEvidence != nil)
			if link.Disposition != "pending" || !found {
				continue
			}
			switch reservation.State {
			case "reserved", "registered", "launch_attempted":
				return RemovalResult{}, pending("creating reservation " + reservation.CommandID + " is still in progress")
			case "launch_unresolved":
				if reservation.ProcessEvidence == nil {
					return RemovalResult{}, pending("creating reservation " + reservation.CommandID + " has no recorded process identity")
				}
				// A process the operator closed (D9) keeps its creator unsettled.
				if stopped, err := manager.linkAndStopProcess(ctx, control, *reservation.ProcessEvidence, closed); err != nil {
					return RemovalResult{}, err
				} else if stopped {
					if err := manager.store.SettleUnresolvedReservation(ctx, reservation.CommandID, *reservation.ProcessEvidence); err != nil {
						return RemovalResult{}, err
					}
				}
			}
		}
	}
	if err := manager.stopLinkedProcesses(ctx, control); err != nil {
		return RemovalResult{}, err
	}
	if err := manager.stopInspections(ctx, control, closed); err != nil {
		return RemovalResult{}, err
	}
	if err := manager.store.SettleRecordedCreators(ctx, control.ControlID, control.Revision); err != nil {
		return RemovalResult{}, err
	}
	result := RemovalResult{ControllerProcess: "proved", Deletion: "not_requested", Creators: RemovalCreators{State: "resolved", Count: creators}}
	switch {
	case known && binding.NativeLocator != "":
		// The conversation belongs to the binding, which an abandon keeps.
		namespace, locator := binding.SubjectNamespace, binding.NativeLocator
		result.NativeSession = RemovalNativeSession{State: "retained", SubjectNamespace: &namespace, SubjectValue: &locator}
	case len(closed) != 0:
		result.NativeSession = RemovalNativeSession{State: "unknown"}
	case !processCreated:
		result.NativeSession = RemovalNativeSession{State: "no_effect"}
	default:
		return RemovalResult{}, pending("the abandoned operation ran a native process but no conversation identity was recorded")
	}
	markOperatorClosed(&result, closed)
	return result, nil
}

// decisionOwed reports a cancel whose decision the core has not yet
// acknowledged while a record-cancel recorder is configured. Every hold
// release path (the removal pass and the sweep) checks it.
func (manager *NativeManager) decisionOwed(control store.BindingControl) bool {
	if control.Source != "cancel" || control.DecisionReported {
		return false
	}
	_, ok := manager.controlCore.(CancelRecorder)
	return ok
}

// reportCancelDecision is the durable record-cancel handshake: until the
// core acknowledges a cancel's decision, every pass retries it and the
// cancel's hold is not released. Without a recorder the decision stays
// local.
func (manager *NativeManager) reportCancelDecision(ctx context.Context, control store.BindingControl) error {
	if !manager.decisionOwed(control) {
		return nil
	}
	recorder := manager.controlCore.(CancelRecorder)
	epoch, found, err := manager.store.CoreAuthorityEpoch(ctx, control.TargetCommandID)
	if err != nil {
		return err
	}
	if !found {
		return pending("the cancelled spawn recorded no core effect authority to record the cancel against")
	}
	record := teamup.CancelRecord{TargetCommandID: control.TargetCommandID, CancelCommandID: "cmd_" + strings.TrimPrefix(control.ControlID, "ctl_"),
		Decision: control.Decision, TargetEffectEpoch: epoch,
		// Both decisions name the obligation: a not-applicable cancel's is final
		// at once and its cleanup report follows the record.
		Obligation: &teamup.ObligationHandover{ID: control.ControlID, Revision: control.Revision, HoldID: control.HoldID}}
	if err := recorder.RecordCancel(ctx, record); err != nil {
		return pending("recording the cancel decision in the core: " + err.Error())
	}
	return manager.store.MarkDecisionReported(ctx, control.ControlID)
}

// CancellationReporter is the report sender that carries a cancel's proof.
type CancellationReporter interface {
	ReportResult(ctx context.Context, commandID string, report teamup.Report) (string, error)
}

// reportCancellationProof tells the core the cancelled spawn's cleanup was
// proved. It is a durable step of the control: the stable key makes a retry
// after a lost answer a duplicate, and any receipt acknowledges it.
func (manager *NativeManager) reportCancellationProof(ctx context.Context, control store.BindingControl) error {
	reporter, ok := manager.reportSender.(CancellationReporter)
	if !ok || reporter == nil {
		return pending("no report sender to carry the cancellation proof")
	}
	epoch, found, err := manager.store.CoreAuthorityEpoch(ctx, control.TargetCommandID)
	if err != nil {
		return err
	}
	if !found {
		return pending("the cancelled spawn recorded no core effect authority to report cancellation against")
	}
	_, err = reporter.ReportResult(ctx, control.TargetCommandID, teamup.Report{
		Key: "rpt_can_" + control.ControlID, Kind: "cancellation", Outcome: "cancelled",
		EffectAuthority: &teamup.EffectAuthority{CommandID: control.TargetCommandID, Epoch: epoch},
		Obligation:      &teamup.ObligationHandover{ID: control.ControlID, Revision: control.Revision, HoldID: control.HoldID},
	})
	if err != nil {
		return pending("reporting the cancellation proof to the core: " + err.Error())
	}
	return nil
}

// cleanupReportKey is the stable key of one obligation revision's report,
// generated before any request and scoped to the control and its revision.
func cleanupReportKey(controlID string, revision int64) string {
	return fmt.Sprintf("rpt_ctl_%s_r%d", controlID, revision)
}

// reportControlCleanup reports the control's final revision from its journaled
// links. The body is a pure function of the journal, so a replay after a
// restart or a lost answer sends the same request under the same key.
func (manager *NativeManager) reportControlCleanup(ctx context.Context, control store.BindingControl) error {
	if manager.controlCore == nil {
		return pending("no core client to report the result")
	}
	built, err := manager.store.CleanupReportFor(ctx, control.ControlID, control.Revision)
	if err != nil {
		return pending("building the cleanup report: " + err.Error())
	}
	report := teamup.CleanupReport{Key: cleanupReportKey(control.ControlID, control.Revision), Revision: built.Revision, Kind: built.Kind, Outcome: built.Outcome}
	for _, link := range built.Links {
		wire := teamup.CleanupLink{Resource: link.Resource, ResourceID: link.ResourceID, Action: link.Action, Disposition: link.Disposition,
			ItemState: link.ItemState, Reason: link.Reason}
		if link.SubjectNamespace != "" {
			wire.Subject = &teamup.CleanupSubject{Namespace: link.SubjectNamespace, Value: link.SubjectValue}
		}
		report.Links = append(report.Links, wire)
	}
	if _, err := manager.controlCore.ReportControlCleanup(ctx, control.ControlID, report); err != nil {
		return fmt.Errorf("report cleanup result: %w", err)
	}
	return nil
}
