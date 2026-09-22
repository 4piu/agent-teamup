package codex

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

// Aliases preserve the shipped Codex schema while the provider-neutral chat
// model is shared with additional harness connectors.
type Attachment = connectorchat.Attachment
type Instruction = connectorchat.Instruction
type historyRequest = connectorchat.HistoryRequest
type deliverySelection = connectorchat.DeliverySelection
type sendRequest = connectorchat.SendRequest
type replyRequest = connectorchat.ReplyRequest
type emptyInput = connectorchat.EmptyInput
type inboxRequest = connectorchat.InboxRequest
type acknowledgeInput = connectorchat.AcknowledgeInput
type bootstrapResponse = connectorchat.BootstrapResponse
type contextSnapshot = connectorchat.ContextSnapshot
