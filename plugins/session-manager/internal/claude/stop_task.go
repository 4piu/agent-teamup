package claude

import "context"

// AbortTurn interrupts the running native turn without cancelling queued input.
// Managed landings have no Submit ledger: the app owns their queue and reports
// which frames it takes through command_lifecycle.
func (c *Controller) AbortTurn(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, directMessageDispatchBound)
	defer cancel()
	outcome, _, err := c.request(ctx, "interrupt", map[string]any{"subtype": "interrupt"})
	if err != nil {
		return err
	}
	if outcome.subtype == "error" {
		return &ControllerError{Kind: ErrorProtocol, Operation: "interrupt", Message: outcome.message, OutcomeUnknown: true}
	}
	return nil
}

// stopped matches only the two interruption results recorded by F-STOP.
func (event streamEnvelope) stopped() bool {
	return event.IsError && event.Subtype == "error_during_execution" &&
		(event.TerminalReason == "aborted_streaming" || event.TerminalReason == "aborted_tools")
}
