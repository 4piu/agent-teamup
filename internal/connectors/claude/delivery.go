package claude

import (
	"context"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const (
	deliveryPollInterval = 250 * time.Millisecond
	maximumDeliveryPage  = 100
)

type DeliveryOutcome = connectorchat.DeliveryOutcome

// DeliveryStore is the provider-neutral core delivery boundary required by
// the managed Claude connector. Its concrete local-room implementation owns
// HTTP/session fencing; this state machine owns only native effect semantics.
type DeliveryStore interface {
	PendingDeliveries(context.Context, string, int) ([]connectorchat.DeliveryDocument, error)
	StartDelivery(context.Context, string, int64) (connectorchat.StartedDelivery, error)
	FinishDelivery(context.Context, connectorchat.DeliveryDocument, DeliveryOutcome) error
}

type NativeDriver interface {
	Execute(context.Context, string, string) (DriverResponse, error)
}

type DeliveryPump struct {
	room    Room
	store   DeliveryStore
	driver  NativeDriver
	method  string
	outcome func(DriverResponse, error) DeliveryOutcome
}

func NewDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	if room == nil || store == nil || driver == nil {
		return nil, errors.New("Claude delivery room, store, and native driver are required")
	}
	return &DeliveryPump{room: room, store: store, driver: driver, method: QueueMethodID, outcome: driverOutcome}, nil
}

func NewCompatibilityDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	if room == nil || store == nil || driver == nil {
		return nil, errors.New("Claude compatibility delivery room, store, and terminal driver are required")
	}
	return &DeliveryPump{room: room, store: store, driver: driver, method: CompatibilityMethodID, outcome: compatibilityDriverOutcome}, nil
}

func NewSessionMessageDeliveryPump(room Room, store DeliveryStore, driver NativeDriver) (*DeliveryPump, error) {
	if room == nil || store == nil || driver == nil {
		return nil, errors.New("Claude session-message delivery room, store, and native driver are required")
	}
	return &DeliveryPump{room: room, store: store, driver: driver, method: SessionMessageMethodID, outcome: sessionMessageDriverOutcome}, nil
}

func (pump *DeliveryPump) Run(ctx context.Context) {
	ticker := time.NewTicker(deliveryPollInterval)
	defer ticker.Stop()
	for {
		_ = pump.ExecutePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (pump *DeliveryPump) ExecutePending(ctx context.Context) error {
	memberID := pump.room.Attachment().MemberID
	if memberID == "" {
		return errors.New("Claude room has no attached Teamup member")
	}
	deliveries, err := pump.store.PendingDeliveries(ctx, memberID, maximumDeliveryPage)
	if err != nil {
		return err
	}
	for _, delivery := range deliveries {
		if err = pump.execute(ctx, delivery); err != nil {
			return err
		}
	}
	return nil
}

func (pump *DeliveryPump) execute(ctx context.Context, pending connectorchat.DeliveryDocument) error {
	started, err := pump.store.StartDelivery(ctx, pending.ID, pending.Revision)
	if err != nil || started.Disposition != "execute" {
		return err
	}
	if started.Delivery.ID != pending.ID || started.Delivery.State != "executing" || started.Delivery.Revision <= pending.Revision {
		return errors.New("Teamup returned an invalid committed Claude delivery start")
	}
	outcome := DeliveryOutcome{State: "failed", Code: "invalid_delivery", Summary: "The connector rejected an invalid Claude queue delivery before native execution."}
	if started.Delivery.MethodID != pump.method || started.Delivery.ContractVersion != 1 || !connectorchat.EmptyJSONObject(started.Delivery.Arguments) {
		return pump.finish(ctx, started.Delivery, outcome)
	}
	message, renderErr := connectorchat.RenderDeliveryMessage(started.Message)
	if renderErr != nil {
		outcome.Code = "invalid_message"
		outcome.Summary = "The connector could not render the Teamup message; no Claude native effect occurred."
		return pump.finish(ctx, started.Delivery, outcome)
	}
	response, driverErr := pump.driver.Execute(ctx, started.Delivery.ID, message)
	outcome = pump.outcome(response, driverErr)
	return pump.finish(ctx, started.Delivery, outcome)
}

func compatibilityDriverOutcome(response DriverResponse, err error) DeliveryOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return DeliveryOutcome{State: "failed", Code: "terminal_not_executed", Summary: "The bound Claude tmux pane was unavailable before terminal input began."}
		}
		return DeliveryOutcome{State: "outcome_unknown", Code: "terminal_result_unknown", Summary: "Terminal input may have reached Claude, but its exact UserPromptSubmit hook receipt was not observed."}
	}
	if response.Version == driverProtocolVersion && response.Outcome == "succeeded" && response.DeliveryID != "" &&
		response.NativeSessionID != "" && response.CommandUUID == "" && response.ReceiptState == "user_prompt_submit" && response.Code == "" && response.Summary == "" {
		return DeliveryOutcome{State: "succeeded", Code: "compatibility_prompt_observed", Summary: "Claude observed the exact terminal-submitted Teamup prompt on the bound native session.", Result: map[string]any{
			"observed_delivery_id": response.DeliveryID,
			"native_session_id":    response.NativeSessionID,
		}}
	}
	return DeliveryOutcome{State: "outcome_unknown", Code: "terminal_result_unknown", Summary: "The Claude compatibility driver returned an invalid receipt after terminal input began."}
}

func sessionMessageDriverOutcome(response DriverResponse, err error) DeliveryOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return DeliveryOutcome{State: "failed", Code: "native_message_not_executed", Summary: "The bound Claude session inbox was unavailable before the native message write began."}
		}
		return DeliveryOutcome{State: "outcome_unknown", Code: "native_message_result_unknown", Summary: "Claude may have accepted the native session message, but its exact UserPromptSubmit hook receipt was not observed."}
	}
	if response.Version == driverProtocolVersion && response.Outcome == "succeeded" && response.DeliveryID != "" &&
		response.NativeSessionID != "" && response.CommandUUID == "" && response.ReceiptState == "user_prompt_submit" && response.Code == "" && response.Summary == "" {
		return DeliveryOutcome{State: "succeeded", Code: "native_session_message_observed", Summary: "Claude's bound native session observed the exact Teamup message from its per-session inbox.", Result: map[string]any{
			"observed_delivery_id": response.DeliveryID,
			"native_session_id":    response.NativeSessionID,
		}}
	}
	return DeliveryOutcome{State: "outcome_unknown", Code: "native_message_result_unknown", Summary: "The Claude native session-message driver returned an invalid receipt after the socket write began."}
}

func driverOutcome(response DriverResponse, err error) DeliveryOutcome {
	if err != nil {
		var failure *DriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return DeliveryOutcome{State: "failed", Code: "native_not_executed", Summary: "The Claude controller was unavailable before any native delivery effect."}
		}
		return DeliveryOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "Claude may have accepted the delivery, but its exact queued receipt was not available."}
	}
	switch response.Outcome {
	case "succeeded":
		if response.CommandUUID == "" || response.NativeSessionID == "" || response.ReceiptState != "queued" || response.Code != "" || response.Summary != "" {
			return DeliveryOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "The Claude driver returned an invalid success receipt after native execution."}
		}
		return DeliveryOutcome{State: "succeeded", Code: "native_queue_accepted", Summary: "Claude accepted one queued message for the bound native session.", Result: map[string]any{
			"queued_command_uuid": response.CommandUUID,
			"native_session_id":   response.NativeSessionID,
		}}
	case "failed":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" {
			return DeliveryOutcome{State: "failed", Code: response.Code, Summary: response.Summary}
		}
	case "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" {
			return DeliveryOutcome{State: "outcome_unknown", Code: response.Code, Summary: response.Summary}
		}
	}
	return DeliveryOutcome{State: "outcome_unknown", Code: "native_result_unknown", Summary: "The Claude driver returned an invalid terminal response after native execution."}
}

func (pump *DeliveryPump) finish(parent context.Context, delivery connectorchat.DeliveryDocument, outcome DeliveryOutcome) error {
	ctx := parent
	if parent.Err() != nil {
		ctx = context.Background()
	}
	finishCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pump.store.FinishDelivery(finishCtx, delivery, outcome)
}
