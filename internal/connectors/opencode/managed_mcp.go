package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"sync"
	"time"
)

// ManagedApp names a managed worker app whose stdio MCP connector is this one:
// the same tools, with the app's own server name and identity.
type ManagedApp struct {
	ServerName, AdapterID, AdapterVersion, SubjectNamespace, AppName string
}

var openCodeApp = ManagedApp{ServerName: "teamup-opencode", AdapterID: "opencode-service", AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace, AppName: "OpenCode"}

func managedServer(room persistentRoom, root string) *mcp.Server {
	return managedServerFor(room, root, openCodeApp.ServerName)
}

func managedServerFor(room persistentRoom, root, serverName string) *mcp.Server {
	state := &toolPresentation{}
	call := func(ctx context.Context, tool string, raw json.RawMessage) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, bridgeRequestTimeout)
		defer cancel()
		text, err := runPresentedTool(ctx, room, root, state, tool, raw)
		if err != nil {
			return nil, nil, err
		}
		return connectorchat.MailboxMCPText(text)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: AdapterVersion}, &mcp.ServerOptions{Instructions: "Teamup is a project chatroom. Send returns at durable admission. Whole-message presentation marks Seen. Call status or a read-only Teamup tool before mutating chat state. Channel instruction changes arrive with successful room-tool results where they fit.", Capabilities: &mcp.ServerCapabilities{}})
	connectorchat.AddCheckedTool(server, &mcp.Tool{Name: "status", Description: "Report this managed worker's Teamup identity and presence."}, func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.EmptyInput) (*mcp.CallToolResult, any, error) {
		return call(ctx, "status", json.RawMessage(`{}`))
	})
	connectorchat.AddMailboxTools(server, connectorchat.MailboxToolHandlers{
		RoomSnapshot: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.SnapshotRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "room_snapshot", raw)
		},
		ReadInstructions: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.ReadInstructionsRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "read_instructions", raw)
		},
		History: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.HistoryRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "history", raw)
		},
		Inbox: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.MailboxRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "inbox", raw)
		},
		Message: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.MessageRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "message", raw)
		},
		Send: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.SendRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "send", raw)
		},
		Leave: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.LeaveInput) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "leave", raw)
		},
		ReactAdd: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "react_add", raw)
		},
		ReactRemove: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "react_remove", raw)
		},
		Reactions: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.ReactionsRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "reactions", raw)
		},
		QuestionSubmit: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.QuestionBatchSubmitInput) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "question_batch_submit", raw)
		},
		QuestionWithdraw: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.QuestionBatchWithdrawInput) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "question_batch_withdraw", raw)
		},
		QuestionBatches: func(ctx context.Context, _ *mcp.CallToolRequest, in connectorchat.QuestionBatchesRequest) (*mcp.CallToolResult, any, error) {
			raw, err := json.Marshal(in)
			if err != nil {
				return nil, nil, err
			}
			return call(ctx, "question_batches", raw)
		},
	})
	connectorchat.AddRoomAdminTools(server, func(ctx context.Context, _ *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
		return call(ctx, tool, raw)
	})
	return server
}

type managedWriter struct{ io.Writer }

func (managedWriter) Close() error { return nil }
func RunManagedMCP(parent context.Context, stdin io.Reader, stdout io.Writer, launch managedlink.Launch, projectRoot string) error {
	return RunManagedMCPFor(parent, stdin, stdout, launch, projectRoot, openCodeApp)
}

// RunManagedMCPFor is RunManagedMCP for another app with the same connector.
func RunManagedMCPFor(parent context.Context, stdin io.Reader, stdout io.Writer, launch managedlink.Launch, projectRoot string, app ManagedApp) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	link, err := managedlink.Open(ctx, launch)
	if err != nil {
		return err
	}
	defer link.Close()
	options := localroom.Options{ProjectRoot: projectRoot, Profile: connectorchat.Profile{AdapterID: app.AdapterID, AdapterVersion: app.AdapterVersion, SubjectNamespace: app.SubjectNamespace, DisplayPrefix: app.AppName}, Subject: launch.Subject, ManagedMemberID: launch.Member, NativeSupport: connectorchat.NativeSupport{Queue: true}, InitialStatus: localroom.AgentStatus{Status: "unknown"}, OnAttached: func(ctx context.Context) { _ = link.Joined(ctx) }, OnConnection: func(ctx context.Context, connected bool) {
		send, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		state := "lost"
		if connected {
			state = "connected"
		}
		_ = link.Status(send, state)
	}}
	room, err := localroom.New(connectorchat.Passive(ctx), options)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), bridgeRequestTimeout)
		defer stop()
		_ = room.Close(closeCtx)
	}()
	server := managedServerFor(room, projectRoot, app.ServerName)
	catalogued := managedCatalogued(server)
	ready := make(chan error, 1)
	go func() {
		err := room.EnsureConnected(ctx)
		if err == nil {
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			err = waitManagedCatalogFor(ctx, app.AppName, catalogued, timer.C, room.LogDiagnostic, func() error {
				return room.StartDelivery(link.Port(room, app.AdapterID, app.AppName))
			})
		}
		ready <- err
		if err != nil {
			cancel()
		}
	}()
	err = server.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(stdin), Writer: managedWriter{stdout}, MaxLineLength: 1 << 20})
	cancel()
	if startErr := <-ready; startErr != nil && !errors.Is(startErr, context.Canceled) {
		return startErr
	}
	return err
}

// OpenCode must receive the tool catalog before the delivery actor can land a turn.
func managedCatalogued(server *mcp.Server) <-chan struct{} {
	catalogued := make(chan struct{})
	var once sync.Once
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, request)
			if method == "tools/list" && err == nil {
				once.Do(func() { close(catalogued) })
			}
			return result, err
		}
	})
	return catalogued
}

func waitManagedCatalog(ctx context.Context, catalogued <-chan struct{}, expired <-chan time.Time, diagnostic func(string), start func() error) error {
	return waitManagedCatalogFor(ctx, "OpenCode", catalogued, expired, diagnostic, start)
}

func waitManagedCatalogFor(ctx context.Context, appName string, catalogued <-chan struct{}, expired <-chan time.Time, diagnostic func(string), start func() error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-catalogued:
	case <-expired:
		// Prefer a catalog already received at the timer boundary.
		select {
		case <-catalogued:
		default:
			diagnostic("Teamup's tools weren't listed by " + appName + " within 10 s; delivering anyway.")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return start()
}
