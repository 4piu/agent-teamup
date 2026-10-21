package operations

import (
	"context"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

type QueryStore interface {
	Get(context.Context, string) (store.Binding, error)
	GetByOrigin(context.Context, string) (store.Binding, error)
	List(context.Context, string, int) ([]store.Binding, string, error)
	BindingRemoval(context.Context, string) (*store.RemovalView, error)
	RecoveryStates(context.Context, []string) (map[string]*store.Recovery, error)
}

// InspectResult is one binding's projection plus its removal detail, null
// when the binding was never removed.
type InspectResult struct {
	store.PublicBinding
	Removal *store.RemovalView `json:"removal"`
}

type BindingSummary struct {
	BindingID                string                    `json:"binding_id"`
	OriginCommandID          string                    `json:"origin_command_id"`
	Revision                 int64                     `json:"revision"`
	BindingState             string                    `json:"binding_state"`
	PauseState               string                    `json:"pause_state"`
	ProfileID                string                    `json:"profile_id"`
	MemberID                 *string                   `json:"member_id"`
	EffectiveSettings        *EffectiveSettingsSummary `json:"effective_settings,omitempty"`
	ConversationState        string                    `json:"conversation_state"`
	ControllerState          string                    `json:"controller_state"`
	TurnState                string                    `json:"turn_state"`
	AttachmentState          string                    `json:"attachment_state"`
	AvailabilityCode         string                    `json:"availability_code"`
	AvailabilityObservedAt   *string                   `json:"availability_observed_at"`
	CreatedAt                string                    `json:"created_at"`
	UpdatedAt                string                    `json:"updated_at"`
	LastAcquiredAt           *string                   `json:"last_acquired_at"`
	LastReleasedAt           *string                   `json:"last_released_at"`
	LastOnlineAt             *string                   `json:"last_online_at"`
	LastFailureAt            *string                   `json:"last_failure_at"`
	ProcessSummary           *processfacts.Summary     `json:"process_summary,omitempty"`
	ConversationCapabilities ConversationCapabilities  `json:"conversation_capabilities"`
	// Recovery is the failed automatic restart still outstanding for the binding, or null.
	Recovery *store.Recovery `json:"recovery"`
}

type ConversationCapabilities struct {
	Steer bool `json:"steer"`
}

type EffectiveSettingsSummary struct {
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
	ObservedAt      string  `json:"observed_at"`
}

type ListResult struct {
	Bindings   []BindingSummary `json:"bindings"`
	NextCursor *string          `json:"next_cursor"`
}

type ConfigurationPair struct {
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
}

type ConfigurationModel struct {
	Model                  string   `json:"model"`
	DisplayName            string   `json:"display_name"`
	Hidden                 bool     `json:"hidden"`
	DefaultReasoningEffort *string  `json:"default_reasoning_effort"`
	ReasoningEfforts       []string `json:"reasoning_efforts"`
}

type ConfigurationOptionsResult struct {
	BindingID  string               `json:"binding_id"`
	Revision   int64                `json:"revision"`
	ObservedAt string               `json:"observed_at"`
	Requested  ConfigurationPair    `json:"requested"`
	Effective  ConfigurationPair    `json:"effective"`
	Models     []ConfigurationModel `json:"models"`
}

func Inspect(ctx context.Context, source QueryStore, input InspectInput) (InspectResult, error) {
	var binding store.Binding
	var err error
	if input.BindingID != nil {
		binding, err = source.Get(ctx, *input.BindingID)
	} else {
		binding, err = source.GetByOrigin(ctx, *input.OriginCommandID)
	}
	if err != nil {
		return InspectResult{}, err
	}
	removal, err := source.BindingRemoval(ctx, binding.ID)
	if err != nil {
		return InspectResult{}, err
	}
	recovery, err := source.RecoveryStates(ctx, []string{binding.ID})
	if err != nil {
		return InspectResult{}, err
	}
	projection := binding.Projection()
	projection.Recovery = recovery[binding.ID]
	return InspectResult{PublicBinding: projection, Removal: removal}, nil
}

func List(ctx context.Context, source QueryStore, input ListInput) (ListResult, error) {
	after := ""
	var err error
	if input.Cursor != nil {
		after, err = DecodeCursor(*input.Cursor)
		if err != nil {
			return ListResult{}, err
		}
	}
	bindings, next, err := source.List(ctx, after, input.Limit)
	if err != nil {
		return ListResult{}, err
	}
	ids := make([]string, len(bindings))
	for i, binding := range bindings {
		ids[i] = binding.ID
	}
	recoveries, err := source.RecoveryStates(ctx, ids)
	if err != nil {
		return ListResult{}, err
	}
	result := ListResult{Bindings: make([]BindingSummary, 0, len(bindings))}
	for _, binding := range bindings {
		var member *string
		if binding.MemberID != "" {
			value := binding.MemberID
			member = &value
		}
		var effective *EffectiveSettingsSummary
		if binding.EffectiveSettings.ObservedAt != nil {
			effective = &EffectiveSettingsSummary{
				Model: binding.EffectiveSettings.Model, ReasoningEffort: binding.EffectiveSettings.ReasoningEffort,
				ObservedAt: *binding.EffectiveSettings.ObservedAt,
			}
		}
		result.Bindings = append(result.Bindings, BindingSummary{
			BindingID: binding.ID, OriginCommandID: binding.OriginCommandID,
			Revision: binding.Revision, BindingState: binding.BindingState, PauseState: binding.PauseState,
			ProfileID: binding.ProfileID, MemberID: member, EffectiveSettings: effective,
			ConversationState: binding.ConversationState, ControllerState: binding.ControllerState,
			TurnState: binding.TurnState, AttachmentState: binding.AttachmentState,
			AvailabilityCode:       binding.AvailabilityCode,
			AvailabilityObservedAt: formatTime(binding.AvailabilityObservedAt),
			CreatedAt:              binding.CreatedAt.Format(time.RFC3339Nano), UpdatedAt: binding.UpdatedAt.Format(time.RFC3339Nano),
			LastAcquiredAt: formatTime(binding.LastAcquiredAt), LastReleasedAt: formatTime(binding.LastReleasedAt),
			LastOnlineAt: formatTime(binding.LastOnlineAt), LastFailureAt: formatTime(binding.LastFailureAt),
			ConversationCapabilities: ConversationCapabilities{Steer: binding.AdapterID == "codex-app-server"},
			Recovery:                 recoveries[binding.ID],
		})
	}
	if next != "" {
		cursor, err := EncodeCursor(next)
		if err != nil {
			return ListResult{}, err
		}
		result.NextCursor = &cursor
	}
	return result, nil
}

func formatTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	formatted := value.Format(time.RFC3339Nano)
	return &formatted
}
