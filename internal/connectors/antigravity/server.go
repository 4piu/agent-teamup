package antigravity

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const serverInstructions = "Teamup is a local chatroom. This connector serves the Antigravity conversation each call comes from. Join this conversation once with join; no tool takes a session ID. Current channel instructions arrive with your first Teamup tool result. Recipients and channel are explicit; messages have urgent, normal or low intent."

func byocProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: ByocAdapterID, AdapterVersion: ByocAdapterVersion, SubjectNamespace: "antigravity", DisplayPrefix: "Antigravity"}
}

// NewServer builds the 25-tool own-app server (connector-tools.yaml).
func (r *router) NewServer() *mcp.Server {
	server := mcp.NewServer(&byocImplementation, &mcp.ServerOptions{Instructions: serverInstructions, Capabilities: &mcp.ServerCapabilities{}})
	connectorchat.AddCheckedTool(server, &mcp.Tool{Name: "join", Description: "Join this Antigravity conversation to the Teamup room once. idempotency_key is a new key for this join (reuse it only to retry the same join)."},
		func(ctx context.Context, request *mcp.CallToolRequest, input joinInput) (*mcp.CallToolResult, any, error) {
			return r.join(ctx, request, input)
		})
	connectorchat.AddCheckedTool(server, &mcp.Tool{Name: "status", Description: "Report this Antigravity conversation's Teamup membership and connectivity."},
		func(ctx context.Context, request *mcp.CallToolRequest, _ connectorchat.EmptyInput) (*mcp.CallToolResult, any, error) {
			return connectorchat.RunStatus(ctx, func(ctx context.Context, bound *connectorchat.StatusBound) (*mcp.CallToolResult, any, error) {
				return r.with(ctx, request, func(a *attachment) (*mcp.CallToolResult, any, error) { return a.statusCall(ctx, bound, request) })
			})
		})
	entry := func(method string) func(context.Context, *mcp.CallToolRequest, any) (*mcp.CallToolResult, any, error) {
		return func(ctx context.Context, request *mcp.CallToolRequest, input any) (*mcp.CallToolResult, any, error) {
			return r.with(ctx, request, func(a *attachment) (*mcp.CallToolResult, any, error) {
				return a.mailboxEntry(ctx, request, method, input)
			})
		}
	}
	connectorchat.AddMailboxTools(server, connectorchat.MailboxToolHandlers{
		RoomSnapshot: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.SnapshotRequest) (*mcp.CallToolResult, any, error) {
			return entry("room_snapshot")(ctx, q, in)
		},
		ReadInstructions: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.ReadInstructionsRequest) (*mcp.CallToolResult, any, error) {
			return entry("read_instructions")(ctx, q, in)
		},
		History: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.HistoryRequest) (*mcp.CallToolResult, any, error) {
			return entry("history")(ctx, q, in)
		},
		Inbox: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.MailboxRequest) (*mcp.CallToolResult, any, error) {
			return entry("inbox")(ctx, q, in)
		},
		Message: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.MessageRequest) (*mcp.CallToolResult, any, error) {
			return entry("message")(ctx, q, in)
		},
		Send: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.SendRequest) (*mcp.CallToolResult, any, error) {
			return r.with(ctx, q, func(a *attachment) (*mcp.CallToolResult, any, error) { return a.send(ctx, q, in) })
		},
		Leave: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
			return r.with(ctx, q, func(a *attachment) (*mcp.CallToolResult, any, error) { return a.leave(ctx, q, in) })
		},
		ReactAdd: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolReactAdd)(ctx, q, in)
		},
		ReactRemove: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolReactRemove)(ctx, q, in)
		},
		Reactions: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.ReactionsRequest) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolReactions)(ctx, q, in)
		},
		QuestionSubmit: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.QuestionBatchSubmitInput) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolQuestionBatchSubmit)(ctx, q, in)
		},
		QuestionWithdraw: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.QuestionBatchWithdrawInput) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolQuestionBatchWithdraw)(ctx, q, in)
		},
		QuestionBatches: func(ctx context.Context, q *mcp.CallToolRequest, in connectorchat.QuestionBatchesRequest) (*mcp.CallToolResult, any, error) {
			return entry(connectorchat.ToolQuestionBatches)(ctx, q, in)
		},
	})
	connectorchat.AddRoomAdminTools(server, func(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
		return r.with(ctx, request, func(a *attachment) (*mcp.CallToolResult, any, error) { return a.roomAdmin(ctx, request, tool, raw) })
	})
	return server
}

// Run serves MCP on input/output until it ends, then retires the attachment.
func (r *router) Run(ctx context.Context, input io.Reader, output io.Writer) error {
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = r.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{Reader: io.NopCloser(connectorchat.WatchInput(input)), Writer: nopWriteCloser{output}, MaxLineLength: -1}
	err := r.NewServer().Run(ctx, transport)
	connectorchat.NoteMCPEnd(ctx, err)
	return err
}

// RunBYOCMCP is `teamup connector antigravity mcp`.
func RunBYOCMCP(ctx context.Context, input io.Reader, output io.Writer) error {
	// The installed room ID is optional : when present it
	// must be valid and match the project the connector runs in.
	roomID := os.Getenv(setupRoomEnv)
	if roomID != "" {
		if err := identity.Validate(roomID, "prj"); err != nil {
			return fmt.Errorf("Antigravity connector has an invalid installed Teamup room ID: %w", err)
		}
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return err
	}
	if workingDirectory, err = filepath.EvalSymlinks(workingDirectory); err != nil {
		return err
	}
	selected, err := project.Discover(ctx, workingDirectory)
	if err != nil {
		return err
	}
	if roomID == "" {
		roomID = selected.Binding.ProjectID
	}
	if selected.Binding.ProjectID != roomID {
		return fmt.Errorf("Antigravity connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", roomID, selected.Binding.ProjectID)
	}
	r := newRouter(ctx, roomID, func(factoryCtx context.Context, subject string) (Room, error) {
		room, err := localroom.New(factoryCtx, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: roomID, NativeSupport: connectorchat.NativeSupport{}})
		if err != nil {
			return nil, err
		}
		return room, nil
	}, func(enrollCtx context.Context, subject, key string) (localroom.JoinResult, error) {
		return localroom.Enroll(enrollCtx, localroom.Options{Profile: byocProfile(), Subject: subject, ExpectedRoomID: roomID}, key)
	})
	return r.Run(ctx, input, output)
}
