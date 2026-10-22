package store

// completion is the outcome of a terminal transition, before persistence.
type completion struct {
	binding         Binding // after applyPatch and the transition
	journalTerminal string
	journalPhase    string
	reportPending   bool
}

// restartConversationClaimed recognizes the current physical acquisition's
// durable ownership receipt, including a subsequently confirmed handback.
// An older conversation's retained owner does not authorize this native ID.
func restartConversationClaimed(b Binding, j Journal) bool {
	return b.ControlOwner != nil && b.ControlOwner.BindingID == b.ID && b.ControlOwner.AcquisitionID == AcquisitionID(j)
}

// completeTransition applies a terminal journal outcome to a binding. It is
// the exact branch logic of Complete, kept free of storage, clocks and
// context so it can be tested on its own; admission checks and persistence
// remain in Complete.
func completeTransition(b Binding, j Journal, terminal string, patch Patch) (completion, error) {
	pausedAcquire := j.Operation == "controller.acquire" && b.PauseState == "resuming"
	applyPatch(&b, patch)
	if terminal == "succeeded" {
		switch j.Operation {
		case "worker.spawn", "worker.enroll":
			b.BindingState = "managed"
			b.ConversationState = "available"
			b.TurnState = "idle"
			if patch.RecoveredControllerAbsent {
				b.ControllerState = "none"
				b.AttachmentState = "unknown"
			} else {
				b.ControllerState = "ready"
				b.AttachmentState = "online"
			}
			b.AvailabilityCode = "ready"
		case "controller.acquire":
			b.BindingState = "managed"
			b.ConversationState = "available"
			b.ControllerState = "ready"
			b.TurnState = "idle"
			b.AttachmentState = "online"
			b.AvailabilityCode = "ready"
		case "controller.release":
			b.ControllerState = "none"
			b.TurnState = "idle"
			b.AttachmentState = "unknown"
		case "worker.clear":
			b.TurnState = "idle"
			if patch.ClearRestartFailure != nil {
				if !restartConversationClaimed(b, j) {
					b.NativeLocator = ""
				}
				b.ControllerState = "none"
				b.AttachmentState = "unknown"
				b.DesiredRunning = false
				b.DesiredSourceAcquisitionID = ""
			} else if b.NativeLocator != "" {
				b.ControllerState = "ready"
				b.AttachmentState = "online"
				b.AvailabilityCode = "ready"
			} else {
				b.ControllerState = "none"
				b.AttachmentState = "unknown"
			}
		}
	}
	if terminal == "succeeded" && j.HasServiceContext && !patch.RecoveredControllerAbsent && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll" || (j.Operation == "worker.clear" && b.ControllerState == "ready") || (j.Operation == "controller.acquire" && !pausedAcquire)) {
		b.DesiredRunning = true
		b.DesiredSourceAcquisitionID = AcquisitionID(j)
		b.RecoveryAttemptConsumed = false
		b.ServiceID = j.ServiceID
		b.EnablementRevision = j.EnablementRevision
		b.IntentionalStopCount = j.IntentionalStopCount
	}
	if terminal == "outcome_unknown" {
		if j.Operation == "controller.acquire" && b.PauseState == "resuming" {
			b.PauseState = "error"
		}
		if j.Operation == "worker.configure" && patch.ConfigureControllerAbsent {
			b.ControllerState = "none"
			b.TurnState = "idle"
			b.AttachmentState = "unknown"
		} else {
			b.ControllerState = "unknown"
			b.TurnState = "unknown"
			b.AttachmentState = "unknown"
		}
		b.AvailabilityCode = "unknown"
	}
	if terminal == "failed" && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll") {
		b.BindingState = "failed"
		b.ControllerState = "none"
		b.AttachmentState = "unknown"
	} else if terminal == "failed" && j.Operation == "controller.acquire" {
		b.ControllerState = "none"
		if b.PauseState == "resuming" {
			b.PauseState = "paused"
		}
	} else if terminal == "failed" && j.Operation == "controller.release" {
		b.ControllerState = "ready"
	}
	if terminal == "succeeded" {
		if err := validateSuccess(j.Operation, b, patch.RecoveredControllerAbsent); err != nil {
			return completion{}, err
		}
	}
	reportPending := j.Origin == JournalOriginCoreCommand && (terminal == "succeeded" || terminal == "failed")
	journalTerminal, journalPhase := terminal, "terminal"
	if j.Operation == "controller.acquire" && terminal == "succeeded" && b.PauseState == "resuming" {
		journalTerminal, journalPhase, reportPending = "", "resume_attached", false
	}
	return completion{binding: b, journalTerminal: journalTerminal, journalPhase: journalPhase, reportPending: reportPending}, nil
}
