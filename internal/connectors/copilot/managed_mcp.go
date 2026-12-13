package copilot

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func managedServer(room *copilotRoom) *mcp.Server {
	return managedServerWithRoom(func(context.Context) (*copilotRoom, error) { return room, nil })
}
func managedServerWithRoom(getRoom func(context.Context) (*copilotRoom, error)) *mcp.Server {
	state := &toolPresentation{}
	call := func(ctx context.Context, tool string, raw json.RawMessage) (*mcp.CallToolResult, any, error) {
		ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
		defer cancel()
		room, err := getRoom(ctx)
		if err != nil {
			return nil, nil, err
		}
		text, err := runPresentedTool(ctx, room, state, managedMethod(tool), raw)
		if err != nil {
			return nil, nil, err
		}
		return connectorchat.MailboxMCPText(text)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "teamup-copilot", Version: AdapterVersion}, &mcp.ServerOptions{Instructions: "Teamup is a project chatroom. Send returns at durable admission. Whole-message presentation marks Seen. Call status or a read-only Teamup tool before mutating chat state. Channel instruction changes arrive with successful room-tool results where they fit.", Capabilities: &mcp.ServerCapabilities{}})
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

func managedMethod(tool string) string {
	switch tool {
	case "room_snapshot":
		return "chat.snapshot"
	case "read_instructions":
		return "chat.instructions"
	default:
		return "chat." + tool
	}
}

var managedTokenPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func managedHTTPHandler(server *mcp.Server, host, token string) http.Handler {
	next := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		wanted := "Bearer " + token
		provided := r.Header.Get("Authorization")
		if r.URL.Path != "/mcp" || r.Host != host || err != nil || remote != "127.0.0.1" || len(provided) != len(wanted) || subtle.ConstantTimeCompare([]byte(provided), []byte(wanted)) != 1 {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func RunManagedMCP(parent context.Context, stdout io.Writer, launch managedlink.Launch, token, projectRoot string) error {
	if !managedTokenPattern.MatchString(token) {
		return errors.New("Managed Copilot needs the agent manager's launch environment.")
	}
	if runtime.GOOS != "windows" {
		return runManagedMCP(parent, stdout, launch, token, projectRoot)
	}

	watched, stop, err := parentexit.Notify(parent)
	if err != nil {
		return err
	}
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- runManagedMCP(watched, stdout, launch, token, projectRoot)
	}()
	select {
	case err := <-done:
		return err
	case <-watched.Done():
	}

	// Give the room a chance to close its session, then let the helper process
	// exit even if teardown is still blocked. Reserve time for process exit
	// within the two-second parent EOF budget.
	grace := time.NewTimer(time.Second)
	defer grace.Stop()
	select {
	case <-done:
	case <-grace.C:
	}
	return watched.Err()
}

func runManagedMCP(parent context.Context, stdout io.Writer, launch managedlink.Launch, token, projectRoot string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	// Publish the listening URL before opening the host link: LoadSession may
	// synchronously discover tools while the host actor is still in Start.
	if _, err = fmt.Fprintf(stdout, "{\"url\":\"http://%s/mcp\"}\n", listener.Addr().String()); err != nil {
		return err
	}
	roomReady := make(chan struct{})
	var attached *copilotRoom
	server := managedServerWithRoom(func(callCtx context.Context) (*copilotRoom, error) {
		select {
		case <-roomReady:
			return attached, nil
		case <-callCtx.Done():
			return nil, callCtx.Err()
		}
	})
	catalogued := managedCatalogued(server)
	httpServer := &http.Server{Handler: managedHTTPHandler(server, listener.Addr().String(), token), ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 30 * time.Second}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()
	defer httpServer.Close()
	link, err := managedlink.Open(ctx, launch)
	if err != nil {
		if runtime.GOOS == "windows" && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer link.Close()
	options := localroom.Options{ProjectRoot: projectRoot, Profile: managedCopilotProfile(), Subject: launch.Subject, ManagedMemberID: launch.Member, NativeSupport: connectorchat.NativeSupport{Queue: true}, InitialStatus: localroom.AgentStatus{Status: "unknown"}, OnAttached: func(ctx context.Context) { _ = link.Joined(ctx) }, OnConnection: func(ctx context.Context, connected bool) {
		send, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		state := "lost"
		if connected {
			state = "connected"
		}
		_ = link.Status(send, state)
	}}
	shared, err := localroom.New(connectorchat.Passive(ctx), options)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), roomRequestTimeout)
		defer stop()
		_ = shared.Close(closeCtx)
	}()
	room := &copilotRoom{Room: shared, subject: launch.Subject, projectRoot: projectRoot}
	attached = room
	close(roomReady)
	ready := make(chan error, 1)
	go func() {
		err := room.EnsureConnected(ctx)
		if err == nil {
			timer := time.NewTimer(10 * time.Second)
			defer timer.Stop()
			err = waitManagedCatalog(ctx, catalogued, timer.C, room.LogDiagnostic, func() error { return room.StartDelivery(link.Port(shared, "copilot-acp", "Copilot")) })
		}
		ready <- err
	}()
	for {
		select {
		case err := <-ready:
			if err != nil {
				return err
			}
			ready = nil
		case err := <-served:
			connectorchat.NoteMCPEnd(ctx, err)
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		case <-link.Done():
			connectorchat.NoteMCPEnd(ctx, nil)
			return nil
		case <-ctx.Done():
			connectorchat.NoteMCPEnd(ctx, nil)
			return ctx.Err()
		}
	}
}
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
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-catalogued:
	case <-expired:
		// Prefer a catalog already received at the timer boundary.
		select {
		case <-catalogued:
		default:
			diagnostic("Teamup's tools weren't listed by Copilot within 10 s; delivering anyway.")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return start()
}
