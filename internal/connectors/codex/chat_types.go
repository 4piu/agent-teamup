package codex

import "github.com/4piu/agent-teamup/internal/connectors/connectorchat"

// Chat tools use the provider-neutral room contract.
type Attachment = connectorchat.Attachment
type Instruction = connectorchat.Instruction
type historyRequest = connectorchat.HistoryRequest
type sendRequest = connectorchat.SendRequest
type replyRequest = connectorchat.ReplyRequest
type emptyInput = connectorchat.EmptyInput
type inboxRequest = connectorchat.InboxRequest
type acknowledgeInput = connectorchat.AcknowledgeInput
type bootstrapResponse = connectorchat.BootstrapResponse
type contextSnapshot = connectorchat.ContextSnapshot
