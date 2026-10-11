package connectorchat

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MailboxMCPTextSizer measures the complete tool result, including the
// response fields that the SDK adds for this request's protocol. It excludes
// JSON-RPC's request-ID envelope, which is not part of the model's tool result.
// Pass the same implementation used to construct the server.
//
// Decision: measure the SDK's response shape, not just the handler's content.
// Serves: the universal encoded tool-result budget. Evidence: SDK v1.8.0 adds
// serverInfo and resultType after the handler, and CallToolResult.MarshalJSON
// itself uses json.Marshal. Alternative: a guessed fixed reserve, which misses
// implementation metadata and escaping. Cost: a request-aware encoder pinned
// against actual transport replies for both supported protocol shapes.
func MailboxMCPTextSizer(request *mcp.CallToolRequest, implementation mcp.Implementation) func(string) (int, error) {
	newProtocol := false
	if request != nil && request.Params != nil {
		version, _ := request.Params.Meta[mcp.MetaKeyProtocolVersion].(string)
		newProtocol = version >= "2026-07-28"
	}
	return func(text string) (int, error) {
		result := mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
		kind := ""
		if newProtocol {
			result.Meta = mcp.Meta{mcp.MetaKeyServerInfo: &implementation}
			kind = "complete"
		}
		// A distinct type avoids the SDK's private resultType field while
		// preserving all its ordinary result fields and their encoding. The
		// SDK's custom marshaler uses this same json.Marshal operation.
		type plainResult mcp.CallToolResult
		encoded, err := json.Marshal(struct {
			plainResult
			ResultType string `json:"resultType,omitempty"`
		}{plainResult: plainResult(result), ResultType: kind})
		return len(encoded), err
	}
}
