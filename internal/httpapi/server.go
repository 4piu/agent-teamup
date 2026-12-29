package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
)

const (
	maxRequestBodyBytes = 256 << 10
	// messageRequestBodyBytes admits a message body at the largest configurable
	// text size, JSON-escaped in the worst case (6 bytes per input byte), plus
	// its envelope. It does not follow the current setting, so an exact replay
	// still reaches the replay lookup after the setting is lowered.
	messageRequestBodyBytes = 6*settings.MaxMessageBytesCeiling + 64<<10
	maxAgentStatusBodyBytes = 64 << 10
	defaultMaxSnapshotBytes = 24 << 20
	defaultSSEKeepalive     = 15 * time.Second
	defaultSSEWriteTimeout  = 5 * time.Second
)

// AgentBootstrapPolicy validates connector-controlled bootstrap context before
// it can create or attach a durable agent member.
type AgentBootstrapPolicy interface {
	AuthorizeAgentBootstrap(context.Context, AgentBootstrapRequest) error
	AdmitAgentBootstrap(context.Context, AgentBootstrapRequest, func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error)
	// AdmitAgentEnrollment runs an explicit BYOC join under the same admission
	// barrier. It must deny managed adapter tuples before enroll runs.
	AdmitAgentEnrollment(context.Context, AgentBootstrapRequest, func() error) error
}

type AgentBootstrapPolicyFunc func(context.Context, AgentBootstrapRequest) error

func (f AgentBootstrapPolicyFunc) AuthorizeAgentBootstrap(ctx context.Context, request AgentBootstrapRequest) error {
	return f(ctx, request)
}

func (f AgentBootstrapPolicyFunc) AdmitAgentBootstrap(ctx context.Context, request AgentBootstrapRequest, issue func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	if err := f(ctx, request); err != nil {
		return chat.AgentAttachment{}, err
	}
	return issue()
}

func (f AgentBootstrapPolicyFunc) AdmitAgentEnrollment(ctx context.Context, request AgentBootstrapRequest, enroll func() error) error {
	if err := f(ctx, request); err != nil {
		return err
	}
	return enroll()
}

// DenyAgentBootstrap is the production default until connector configuration
// supplies a policy implementation.
type DenyAgentBootstrap struct{}

func (DenyAgentBootstrap) AuthorizeAgentBootstrap(context.Context, AgentBootstrapRequest) error {
	return chat.ErrForbidden
}

func (DenyAgentBootstrap) AdmitAgentBootstrap(context.Context, AgentBootstrapRequest, func() (chat.AgentAttachment, error)) (chat.AgentAttachment, error) {
	return chat.AgentAttachment{}, chat.ErrForbidden
}

func (DenyAgentBootstrap) AdmitAgentEnrollment(context.Context, AgentBootstrapRequest, func() error) error {
	return chat.ErrForbidden
}

type Config struct {
	WebUIProcessID func() int
	// Profiling is set when the server process starts with profiling enabled.
	Profiling            bool
	Repository           *chat.Repository
	AgentBootstrap       AgentBootstrapPolicy
	PluginAdministration PluginAdministration
	PluginPackages       *PluginPackages
	// Config serves the configuration routes; nil answers config_unavailable.
	Config ConfigService
	// SettingsSnapshot returns the live room settings for agent bootstrap.
	SettingsSnapshot func() settings.Snapshot
	// SettingsSnapshotFor returns the settings one member is told: the room
	// values with that member's overrides. Nil means no member has overrides.
	SettingsSnapshotFor   func(memberID string) settings.Snapshot
	ServiceDirectory      ServiceDirectory
	HostDirectory         plugins.HostDirectory
	ServiceAuthentication ServiceAuthentication
	ServiceCommands       ServiceCommands
	ChannelDeleteBarrier  chat.ChannelDeleteBarrier
	Ready                 func() bool
	// Gate admits uses. A nil gate admits everything, for tests that build
	// the API alone.
	Gate              *activity.Gate
	OnPresenceChanged func()
	SSEKeepalive      time.Duration
	SSEKeepaliveC     <-chan time.Time
	SSEWriteTimeout   time.Duration
	EventBatchWindow  time.Duration
	EventBatchAfter   func(time.Duration) <-chan time.Time
	OnDurableScan     func()
	MaxSnapshotBytes  int
}

type Server struct {
	webUIProcessID        func() int
	resourceState         resourceState
	profiling             bool
	profileContext        context.Context
	profileCancel         context.CancelFunc
	repository            *chat.Repository
	agentBootstrap        AgentBootstrapPolicy
	pluginAdministration  PluginAdministration
	pluginPackages        *PluginPackages
	config                ConfigService
	settingsSnapshot      func() settings.Snapshot
	settingsSnapshotFor   func(memberID string) settings.Snapshot
	serviceDirectory      ServiceDirectory
	hostDirectory         plugins.HostDirectory
	serviceAuthentication ServiceAuthentication
	serviceCommands       ServiceCommands
	channelDeleteBarrier  chat.ChannelDeleteBarrier
	ready                 func() bool
	gate                  *activity.Gate
	onPresenceChanged     func()
	streamContext         context.Context
	streamCancel          context.CancelFunc
	stopStreams           sync.Once
	streamMu              sync.Mutex
	streamStopped         bool
	activeStreams         int
	streamsIdle           chan struct{}
	sseKeepalive          time.Duration
	sseKeepaliveC         <-chan time.Time
	sseWriteTimeout       time.Duration
	eventBatchWindow      time.Duration
	eventBatchAfter       func(time.Duration) <-chan time.Time
	onDurableScan         func()
	maxSnapshotBytes      int
}

func New(config Config) (*Server, error) {
	if config.Repository == nil {
		return nil, errors.New("HTTP API requires a chat repository")
	}
	if _, err := workerSchemas(); err != nil {
		return nil, fmt.Errorf("compile worker interface: %w", err)
	}
	if config.SettingsSnapshot == nil {
		repository := config.Repository
		config.SettingsSnapshot = func() settings.Snapshot {
			snapshot, _ := settings.NewSnapshot(repository.Settings())
			return snapshot
		}
	}
	if config.SettingsSnapshotFor == nil {
		snapshot := config.SettingsSnapshot
		config.SettingsSnapshotFor = func(string) settings.Snapshot { return snapshot() }
	}
	if config.AgentBootstrap == nil {
		config.AgentBootstrap = DenyAgentBootstrap{}
	}
	if config.Ready == nil {
		config.Ready = func() bool { return true }
	}
	if config.OnPresenceChanged == nil {
		config.OnPresenceChanged = func() {}
	}
	if config.SSEKeepalive <= 0 {
		config.SSEKeepalive = defaultSSEKeepalive
	}
	if config.SSEWriteTimeout <= 0 {
		config.SSEWriteTimeout = defaultSSEWriteTimeout
	}
	if config.EventBatchWindow < 0 {
		return nil, errors.New("event batch window cannot be negative")
	}
	if config.EventBatchAfter == nil {
		config.EventBatchAfter = time.After
	}
	if config.MaxSnapshotBytes <= 0 {
		config.MaxSnapshotBytes = defaultMaxSnapshotBytes
	}
	profileContext := context.Background()
	var profileCancel context.CancelFunc
	if config.Profiling {
		profileContext, profileCancel = context.WithCancel(profileContext)
	}
	streamContext, streamCancel := context.WithCancel(context.Background())
	streamsIdle := make(chan struct{})
	close(streamsIdle)
	return &Server{
		webUIProcessID: config.WebUIProcessID,
		profiling:      config.Profiling, profileContext: profileContext, profileCancel: profileCancel,
		repository: config.Repository, agentBootstrap: config.AgentBootstrap,
		pluginAdministration:  config.PluginAdministration,
		pluginPackages:        config.PluginPackages,
		config:                config.Config,
		settingsSnapshot:      config.SettingsSnapshot,
		settingsSnapshotFor:   config.SettingsSnapshotFor,
		serviceDirectory:      config.ServiceDirectory,
		hostDirectory:         config.HostDirectory,
		serviceAuthentication: config.ServiceAuthentication,
		serviceCommands:       config.ServiceCommands,
		channelDeleteBarrier:  config.ChannelDeleteBarrier,
		ready:                 config.Ready, onPresenceChanged: config.OnPresenceChanged,
		gate:          config.Gate,
		streamContext: streamContext, streamCancel: streamCancel,
		streamsIdle:  streamsIdle,
		sseKeepalive: config.SSEKeepalive, sseWriteTimeout: config.SSEWriteTimeout,
		sseKeepaliveC:    config.SSEKeepaliveC,
		eventBatchWindow: config.EventBatchWindow, eventBatchAfter: config.EventBatchAfter,
		onDurableScan:    config.OnDurableScan,
		maxSnapshotBytes: config.MaxSnapshotBytes,
	}, nil
}

// StopProfiles cancels any CPU recording as soon as shutdown begins.
func (server *Server) StopProfiles() {
	if server.profileCancel != nil {
		server.profileCancel()
	}
}

// StopStreams promptly ends all open event streams before the HTTP server is
// drained. It is safe to call more than once.
func (server *Server) StopStreams() {
	server.stopStreams.Do(func() {
		server.streamMu.Lock()
		server.streamStopped = true
		server.streamMu.Unlock()
		server.streamCancel()
	})
}

// WaitStreams waits until every registered SSE handler has unregistered.
func (server *Server) WaitStreams(ctx context.Context) error {
	server.streamMu.Lock()
	idle := server.streamsIdle
	server.streamMu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (server *Server) beginStream() bool {
	server.streamMu.Lock()
	defer server.streamMu.Unlock()
	if server.streamStopped {
		return false
	}
	if server.activeStreams == 0 {
		server.streamsIdle = make(chan struct{})
	}
	server.activeStreams++
	return true
}

func (server *Server) endStream() {
	server.streamMu.Lock()
	defer server.streamMu.Unlock()
	server.activeStreams--
	if server.activeStreams == 0 {
		close(server.streamsIdle)
	}
}

// Register mounts the API under /v1/. It must only be served behind the
// verified local listener, which admits peers with the server's UID: session
// bootstrap and POST /v1/activity rely on that check, and a use is counted
// before authentication. Standalone httptest fixtures do not establish it.
func (server *Server) Register(outer *http.ServeMux) {
	mux := http.NewServeMux()
	outer.Handle("/v1/", server.pluginPackageErrors(server.intent(mux)))
	mux.HandleFunc("POST /v1/workers", server.authenticated(server.createWorker))
	mux.HandleFunc("POST /v1/workers/{member_id}/commands", server.authenticated(server.createWorkerCommand))
	mux.HandleFunc("GET /v1/workers/open-commands", server.authenticated(server.listOpenWorkerCommands))
	mux.HandleFunc("GET /v1/workers/{member_id}/commands", server.authenticated(server.listWorkerCommands))
	mux.HandleFunc("GET /v1/workers/{member_id}/commands/{command_id}", server.authenticated(server.getWorkerCommand))
	mux.HandleFunc("GET /v1/hosts/self/commands", server.listHostCommands)
	mux.HandleFunc("POST /v1/hosts/self/commands/{command_action}", server.postWorkerResult)
	mux.HandleFunc("GET /v1/hosts", server.authenticatedNoQuery(server.listHosts))
	mux.HandleFunc("POST /v1/hosts/{host_id}/candidates:refresh", server.authenticated(server.refreshHostCandidates))
	mux.HandleFunc("PUT /v1/hosts/self", server.putHostReport)
	mux.HandleFunc("PUT /v1/hosts/self/workers/{member_id}", server.putWorkerReport)
	mux.HandleFunc("PUT /v1/hosts/self/workers/{member_id}/activity", server.putWorkerActivity)
	mux.HandleFunc("GET /v1/workers/{member_id}/conversation", server.roomReadAuthenticated(server.getWorkerConversation))
	mux.HandleFunc("GET /v1/workers/{member_id}/app-commands", server.roomReadAuthenticated(server.getWorkerAppCommands))
	mux.HandleFunc("POST /v1/workers/{member_id}/conversation:send", server.authenticated(server.sendWorkerConversation))
	mux.HandleFunc("GET /v1/hosts/self/conversation-reads", server.pollConversationReads)
	mux.HandleFunc("POST /v1/hosts/self/conversation-reads/{read_id}", server.answerConversationRead)
	mux.HandleFunc("POST /v1/activity", server.postActivity)
	mux.HandleFunc("POST /v1/sessions/operator", server.operatorBootstrap)
	mux.HandleFunc("POST /v1/sessions/agent", server.agentBootstrapHandler)
	mux.HandleFunc("POST /v1/sessions/agent:join", server.agentJoinHandler)
	mux.HandleFunc("POST /v1/session:heartbeat", server.heartbeat)
	mux.HandleFunc("GET /v1/session/service-context", server.getServiceContext)
	mux.HandleFunc("DELETE /v1/session", server.closeSession)
	mux.HandleFunc("POST /v1/session:leave", server.authenticatedNoQuery(server.leaveRoom))
	mux.HandleFunc("GET /v1/members", server.roomReadAuthenticatedNoQuery(server.listMembers))
	mux.HandleFunc("GET /v1/members/{member_id}", server.roomReadAuthenticatedNoQuery(server.getMember))
	mux.HandleFunc("GET /v1/members/{member_id}/dismissal", server.roomReadAuthenticatedNoQuery(server.getDismissal))
	mux.HandleFunc("PATCH /v1/members/{member_id}", server.authenticatedNoQuery(server.updateMember))
	// net/http wildcards must occupy a full path segment. The action routers
	// preserve the public colon-action spelling while parsing that segment.
	mux.HandleFunc("POST /v1/members/{member_action}", server.memberActionRoute)
	mux.HandleFunc("PUT /v1/members/{member_id}/profile", server.authenticatedNoQuery(server.updateProfile))
	mux.HandleFunc("GET /v1/room/instructions", server.roomReadAuthenticatedNoQuery(server.getRoomInstructions))
	mux.HandleFunc("PUT /v1/room/instructions", server.authenticatedNoQuery(server.putRoomInstructions))
	mux.HandleFunc("GET /v1/channels", server.roomReadAuthenticatedNoQuery(server.listChannels))
	mux.HandleFunc("POST /v1/channels", server.authenticatedNoQuery(server.createChannel))
	mux.HandleFunc("GET /v1/channels/{channel_id}", server.roomReadAuthenticatedNoQuery(server.getChannel))
	mux.HandleFunc("PATCH /v1/channels/{channel_id}", server.authenticatedNoQuery(server.updateChannel))
	mux.HandleFunc("POST /v1/channels/{channel_action}", server.authenticatedNoQuery(server.channelAction))
	mux.HandleFunc("GET /v1/channels/{channel_id}/cohort", server.roomReadAuthenticatedNoQuery(server.getCohort))
	mux.HandleFunc("PUT /v1/channels/{channel_id}/cohort", server.authenticatedNoQuery(server.putCohort))
	mux.HandleFunc("GET /v1/channels/{channel_id}/instructions", server.roomReadAuthenticatedNoQuery(server.getInstruction))
	mux.HandleFunc("PUT /v1/channels/{channel_id}/instructions", server.authenticatedNoQuery(server.putInstruction))
	mux.HandleFunc("POST /v1/messages", server.authenticatedNoQuery(server.createMessage))
	mux.HandleFunc("POST /v1/bridge/messages", server.createBridgeMessage)
	mux.HandleFunc("GET /v1/messages", server.roomReadAuthenticated(server.listMessages))
	mux.HandleFunc("GET /v1/messages:batch-get", server.roomReadAuthenticated(server.batchGetMessages))
	mux.HandleFunc("GET /v1/messages/{message_id}", server.roomReadAuthenticatedNoQuery(server.getMessage))
	mux.HandleFunc("POST /v1/messages/{message_id}/reactions", server.authenticatedNoQuery(server.addReaction))
	mux.HandleFunc("DELETE /v1/messages/{message_id}/reactions", server.authenticatedNoQuery(server.removeReaction))
	mux.HandleFunc("GET /v1/messages/{message_id}/reactions", server.roomReadAuthenticated(server.listReactions))
	mux.HandleFunc("POST /v1/messages/{message_id}/question-batch:submit", server.authenticatedNoQuery(server.submitQuestionBatch))
	mux.HandleFunc("POST /v1/messages/{message_id}/question-batch:withdraw", server.authenticatedNoQuery(closeQuestionBatch("withdraw", server.repository.WithdrawQuestionBatch)))
	mux.HandleFunc("POST /v1/messages/{message_id}/question-batch:dismiss", server.authenticatedNoQuery(closeQuestionBatch("dismiss", server.repository.DismissQuestionBatch)))
	mux.HandleFunc("GET /v1/members/{member_id}/question-batches", server.authenticated(server.listQuestionBatches))
	mux.HandleFunc("GET /v1/members/{member_id}/client-record", server.authenticatedNoQuery(server.getClientRecord))
	mux.HandleFunc("PUT /v1/members/{member_id}/client-record", server.authenticatedNoQuery(server.putClientRecord))
	mux.HandleFunc("GET /v1/members/{member_id}/messages", server.authenticated(server.listOwnMessages))
	mux.HandleFunc("GET /v1/members/{member_id}/messages:summary", server.authenticated(server.getOwnMessagesSummary))
	mux.HandleFunc("PUT /v1/members/{member_id}/bookmarks/{message_id}", server.authenticatedNoQuery(server.addBookmark))
	mux.HandleFunc("DELETE /v1/members/{member_id}/bookmarks/{message_id}", server.authenticatedNoQuery(server.removeBookmark))
	mux.HandleFunc("GET /v1/members/{member_id}/bookmarks", server.authenticated(server.listBookmarks))
	mux.HandleFunc("GET /v1/members/{member_id}/inbox", server.authenticated(server.listInbox))
	mux.HandleFunc("GET /v1/members/{member_id}/unread", server.authenticated(server.getUnread))
	mux.HandleFunc("POST /v1/members/{member_id}/inbox:seen-through", server.authenticatedFinishNoQuery(server.markInboxSeenThrough))
	mux.HandleFunc("POST /v1/members/{member_id}/inbox:seen", server.authenticatedFinishNoQuery(server.markInboxSeen))
	mux.HandleFunc("GET /v1/project", server.roomReadAuthenticatedNoQuery(server.getProject))
	mux.HandleFunc("GET /v1/diagnostics/resources", server.authenticatedNoQuery(server.resourceDiagnostics))
	mux.HandleFunc("GET /v1/diagnostics/storage", server.authenticatedNoQuery(server.storageDiagnostics))
	mux.HandleFunc("GET /v1/diagnostics/profiles/{kind}", server.roomReadAuthenticated(server.profile))
	mux.HandleFunc("POST /v1/backup", server.authenticatedNoQuery(server.createBackup))
	mux.HandleFunc("GET /v1/config", server.roomReadAuthenticatedNoQuery(server.getConfig))
	mux.HandleFunc("POST /v1/config:reload", server.authenticatedNoQuery(server.reloadConfig))
	mux.HandleFunc("PUT /v1/config/{section}", server.authenticatedNoQuery(server.putConfigSection))
	mux.HandleFunc("PUT /v1/config/{section}/{plugin_id}", server.authenticatedNoQuery(server.putConfigSection))
	mux.HandleFunc("GET /v1/attachments", server.authenticated(server.listAttachments))
	mux.HandleFunc("GET /v1/attachments/{attachment_id}", server.roomReadAuthenticatedNoQuery(server.getAttachment))
	mux.HandleFunc("DELETE /v1/attachments/{attachment_id}", server.authenticatedNoQuery(server.removeAttachment))
	mux.HandleFunc("GET /v1/snapshot", server.roomReadAuthenticatedNoQuery(server.getSnapshot))
	mux.HandleFunc("POST /v1/plugin-packages", server.authenticatedSource(server.stagePluginPackage))
	mux.HandleFunc("POST /v1/plugin-packages/{package_action}", server.authenticatedSource(server.installPluginPackage))
	mux.HandleFunc("DELETE /v1/plugin-packages/{package_id}", server.authenticatedSource(server.deletePluginPackage))
	mux.HandleFunc("GET /v1/plugin-releases", server.authenticatedNoQuery(server.listPluginReleases))
	mux.HandleFunc("POST /v1/plugin-releases:install", server.authenticatedNoQuery(server.installPluginRelease))
	mux.HandleFunc("GET /v1/plugins", server.authenticatedNoQuery(server.listPlugins))
	mux.HandleFunc("GET /v1/plugins/{plugin_id}", server.authenticatedNoQuery(server.getPlugin))
	mux.HandleFunc("PUT /v1/plugins/{plugin_id}/enablement", server.authenticatedNoQuery(server.putPluginEnablement))
	mux.HandleFunc("POST /v1/plugins/{plugin_action}", server.authenticatedNoQuery(server.pluginAction))
	mux.HandleFunc("GET /v1/services", server.authenticatedNoQuery(server.listServices))
	mux.HandleFunc("GET /v1/services/{service_id}", server.authenticatedNoQuery(server.getService))
	mux.HandleFunc("POST /v1/services/{service_action}", server.serviceAction)
	mux.HandleFunc("POST /v1/services/{service_id}/commands", server.authenticatedNoQuery(server.submitServiceCommand))
	mux.HandleFunc("POST /v1/services/{service_id}/changes", server.publishServiceChanges)
	mux.HandleFunc("GET /v1/service-commands", server.authenticated(server.listServiceCommands))
	mux.HandleFunc("GET /v1/service-commands/{command_id}", server.authenticatedNoQuery(server.getServiceCommand))
	mux.HandleFunc("POST /v1/service-commands:claim", server.claimServiceCommand)
	mux.HandleFunc("POST /v1/service-commands/{command_action}", server.serviceCommandActionRoute)
	mux.HandleFunc("POST /v1/members/{member_id}/limit-retry", server.authenticatedNoQuery(server.retryMemberLimit))
	mux.HandleFunc("PUT /v1/session/agent-status", server.authenticatedNoQuery(server.putAgentStatus))
	mux.HandleFunc("PUT /v1/session/human-status", server.authenticatedNoQuery(server.putHumanStatus))
	mux.HandleFunc("POST /v1/session/human-activity", server.authenticatedNoQuery(server.postHumanActivity))
	mux.HandleFunc("GET /v1/events", server.events)

	// Methodless twins let the public API keep a JSON error envelope for method
	// mismatches; the method-qualified patterns above remain more specific.
	for _, pattern := range []string{
		"/v1/room/instructions",
		"/v1/sessions/operator", "/v1/sessions/agent", "/v1/session:heartbeat", "/v1/session/service-context", "/v1/session",
		"/v1/members", "/v1/members/{member_id}", "/v1/members/{member_id}/profile",
		"/v1/channels", "/v1/channels/{channel_id}", "/v1/channels/{channel_id}/cohort",
		"/v1/channels/{channel_id}/instructions", "/v1/messages", "/v1/bridge/messages", "/v1/messages/{message_id}",
		"/v1/messages:batch-get",
		"/v1/messages/{message_id}/reactions", "/v1/messages/{message_id}/question-batch:submit",
		"/v1/messages/{message_id}/question-batch:withdraw", "/v1/messages/{message_id}/question-batch:dismiss", "/v1/members/{member_id}/question-batches",
		"/v1/messages/{message_id}/deliveries", "/v1/deliveries", "/v1/deliveries/{delivery_id}",
		"/v1/members/{member_id}/queue:clear", "/v1/members/{member_id}/limit-retry",
		"/v1/session/delivery-inputs:start", "/v1/delivery-inputs/{input_id}/messages", "/v1/delivery-inputs/{input_action}",
		"/v1/members/{member_id}/inbox", "/v1/members/{member_id}/inbox-cursor", "/v1/members/{member_id}/unread",
		"/v1/members/{member_id}/client-record", "/v1/members/{member_id}/messages", "/v1/members/{member_id}/messages:summary",
		"/v1/project", "/v1/snapshot", "/v1/session/agent-status", "/v1/session/human-status", "/v1/session/human-activity", "/v1/events",
		"/v1/attachments", "/v1/attachments/{attachment_id}",
		"/v1/plugin-packages", "/v1/plugin-packages/{package_id}", "/v1/backup", "/v1/diagnostics/storage", "/v1/diagnostics/resources", "/v1/diagnostics/profiles/{kind}", "/v1/plugin-releases", "/v1/plugin-releases:install", "/v1/plugins", "/v1/plugins/{plugin_id}", "/v1/plugins/{plugin_id}/enablement",
		"/v1/services", "/v1/services/{service_id}",
		"/v1/services/{service_id}/commands", "/v1/services/{service_id}/changes", "/v1/service-commands", "/v1/service-commands/{command_id}",
		"/v1/service-commands:claim", "/v1/activity",
	} {
		mux.HandleFunc(pattern, methodNotAllowed)
	}
	mux.HandleFunc("/v1/", apiNotFound)
}

type activityClass bool

const (
	passive activityClass = false
	active  activityClass = true
)

// activityOf determines whether a request counts as activity before admission.
func (server *Server) activityOf(request *http.Request) activityClass {
	if request.Method == http.MethodGet && request.URL.Path == "/v1/events" {
		return passive
	}
	if request.Header.Get(activity.IntentHeader) == activity.IntentPassive {
		return passive
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		return passive
	}
	role, ok := server.repository.PeekSessionRole(credential)
	if !ok || role == session.RoleService {
		return passive
	}
	return active
}

// intent validates the header, then admits active requests before routing.
func (server *Server) intent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		values := request.Header.Values(activity.IntentHeader)
		events := request.URL.Path == "/v1/events"
		intent := activity.IntentUse
		if events {
			intent = activity.IntentPassive
		}
		finalizing := drainFinalizingRoute(request)
		switch {
		case len(values) == 0:
		case len(values) == 1 && (values[0] == activity.IntentUse || values[0] == activity.IntentPassive):
			intent = values[0]
		default:
			writeIntentError(writer, "Teamup-Intent must be exactly one of use or passive")
			return
		}
		if events && intent == activity.IntentUse {
			writeIntentError(writer, "the event stream is always passive")
			return
		}
		if server.activityOf(request) == active && server.gate != nil {
			settle, err := server.gate.AdmitUse(request.Context())
			if errors.Is(err, activity.ErrDraining) {
				if !finalizing {
					writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "not_admitted_draining", Message: "server is draining; the request was not admitted", Details: map[string]any{}})
					return
				}
			} else if err != nil {
				return
			}
			if settle != nil {
				defer settle.Done()
			}
		}
		next.ServeHTTP(writer, request)
	})
}

// drainFinalizingRoute reports the routes that settle or maintain existing
// work, which the repository still serves during drain: heartbeats, status
// reports, mailbox presentation reports and command result reports,
// and session close.
// Active finalizers count while admission is open. During drain they may
// finish without reopening the gate.
func drainFinalizingRoute(request *http.Request) bool {
	path := request.URL.Path
	switch request.Method {
	case http.MethodPost:
		return path == "/v1/session:heartbeat" ||
			(strings.HasPrefix(path, "/v1/members/") && (strings.HasSuffix(path, "/inbox:seen") || strings.HasSuffix(path, "/inbox:seen-through"))) ||
			(strings.HasPrefix(path, "/v1/service-commands/") && strings.HasSuffix(path, ":report-result"))
	case http.MethodPut:
		return path == "/v1/session/agent-status"
	case http.MethodDelete:
		return path == "/v1/session"
	}
	return false
}

func writeIntentError(writer http.ResponseWriter, message string) {
	writeError(writer, apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: message, Details: map[string]any{"field": activity.IntentHeader}})
}

// postActivity finishes the activity probe. Classification and any active
// admission already happened in intent.
func (server *Server) postActivity(writer http.ResponseWriter, request *http.Request) {
	if request.ContentLength != 0 {
		writeError(writer, apiError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "activity takes no body"})
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}

func methodNotAllowed(writer http.ResponseWriter, _ *http.Request) {
	writeError(writer, apiError{Status: http.StatusMethodNotAllowed, Code: "method_not_allowed", Message: "method is not allowed for this resource"})
}

func apiNotFound(writer http.ResponseWriter, _ *http.Request) {
	writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
}

func (server *Server) memberAction(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	value := request.PathValue("member_action")
	index := strings.LastIndexByte(value, ':')
	if index <= 0 {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	request.SetPathValue("member_id", value[:index])
	switch value[index+1:] {
	case "dismiss":
		server.dismissMember(writer, request, snapshot, actor)
	case "detach-current-session":
		server.detachMember(writer, request, snapshot, actor)
	default:
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
	}
}

func (server *Server) channelAction(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
	value := request.PathValue("channel_action")
	index := strings.LastIndexByte(value, ':')
	if index <= 0 {
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
		return
	}
	request.SetPathValue("channel_id", value[:index])
	switch value[index+1:] {
	case "archive":
		server.archiveChannel(writer, request, snapshot, actor)
	case "delete":
		server.deleteChannel(writer, request, snapshot, actor)
	default:
		writeError(writer, apiError{Status: http.StatusNotFound, Code: "not_found", Message: "resource was not found"})
	}
}

type authenticatedHandler func(http.ResponseWriter, *http.Request, session.Session, chat.Actor)

func (server *Server) memberActionRoute(writer http.ResponseWriter, request *http.Request) {
	server.authenticatedNoQuery(server.memberAction)(writer, request)
}

func (server *Server) authenticatedNoQuery(next authenticatedHandler) http.HandlerFunc {
	return server.authenticated(func(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
		if request.URL.RawQuery != "" {
			writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
			return
		}
		next(writer, request, snapshot, actor)
	})
}

func (server *Server) authenticated(next authenticatedHandler) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if !server.requireReady(writer) {
			return
		}
		credential, err := session.ParseAuthorizationHeader(request.Header)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		snapshot, err := server.repository.Heartbeat(request.Context(), credential)
		if err != nil {
			server.onPresenceChanged()
			writeError(writer, mapError(err))
			return
		}
		server.observeOperatorPeer(request, snapshot)
		setExpiryHeader(writer, snapshot)
		next(writer, request, snapshot, chat.ActorFromSession(snapshot))
	}
}

func (server *Server) roomReadAuthenticatedNoQuery(next authenticatedHandler) http.HandlerFunc {
	return server.roomReadAuthenticated(func(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
		if request.URL.RawQuery != "" {
			writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
			return
		}
		next(writer, request, snapshot, actor)
	})
}

// roomReadAuthenticated preserves ordinary room authentication while allowing
// only explicitly registered read routes to accept a current room.read service.
func (server *Server) roomReadAuthenticated(next authenticatedHandler) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if !server.requireReady(writer) {
			return
		}
		credential, err := session.ParseAuthorizationHeader(request.Header)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		roomSession, roomErr := server.repository.Heartbeat(request.Context(), credential)
		if roomErr == nil {
			server.observeOperatorPeer(request, roomSession)
			setExpiryHeader(writer, roomSession)
			next(writer, request, roomSession, chat.ActorFromSession(roomSession))
			return
		}
		if server.serviceAuthentication == nil || !isRoomAuthenticationError(roomErr) {
			server.onPresenceChanged()
			writeError(writer, mapError(roomErr))
			return
		}
		service, serviceErr := server.serviceAuthentication.AuthenticateService(request.Context(), credential)
		if serviceErr != nil {
			server.onPresenceChanged()
			writeError(writer, mapPluginError(serviceErr))
			return
		}
		setExpiryHeader(writer, service.Session)
		next(writer, request, service.Session, chat.Actor{})
	}
}

// authenticatedFinish preserves ordinary heartbeat semantics while ready. If
// BeginDrain wins the race before that heartbeat enters repository
// serialization, only ErrServerStopping falls back to a nonrenewing lookup.
func (server *Server) authenticatedFinishNoQuery(next authenticatedHandler) http.HandlerFunc {
	return server.authenticatedFinish(func(writer http.ResponseWriter, request *http.Request, snapshot session.Session, actor chat.Actor) {
		if request.URL.RawQuery != "" {
			writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
			return
		}
		next(writer, request, snapshot, actor)
	})
}

func (server *Server) authenticatedFinish(next authenticatedHandler) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		credential, err := session.ParseAuthorizationHeader(request.Header)
		if err != nil {
			writeError(writer, mapError(err))
			return
		}
		var snapshot session.Session
		if server.ready() {
			snapshot, err = server.repository.Heartbeat(request.Context(), credential)
			if err == nil {
				server.observeOperatorPeer(request, snapshot)
				setExpiryHeader(writer, snapshot)
				next(writer, request, snapshot, chat.ActorFromSession(snapshot))
				return
			}
			if !errors.Is(err, chat.ErrServerStopping) {
				server.onPresenceChanged()
				writeError(writer, mapError(err))
				return
			}
		}
		if !server.repository.IsDraining() {
			server.requireReady(writer)
			return
		}
		snapshot, err = server.repository.LookupSession(request.Context(), credential)
		if err != nil {
			server.onPresenceChanged()
			writeError(writer, mapError(err))
			return
		}
		server.observeOperatorPeer(request, snapshot)
		setExpiryHeader(writer, snapshot)
		next(writer, request, snapshot, chat.ActorFromSession(snapshot))
	}
}

type OperatorBootstrapRequest struct {
	Client            json.RawMessage `json:"client,omitempty"`
	Tab               json.RawMessage `json:"tab,omitempty"`
	AttachHuman       *bool           `json:"attach_human"`
	ConnectorProtocol protocolNumber  `json:"connector_protocol"`
}

type AgentBootstrapRequest struct {
	ConnectorProtocol protocolNumber `json:"connector_protocol,omitempty"`
	AdapterID         string         `json:"adapter_id"`
	AdapterVersion    string         `json:"adapter_version"`
	SubjectNamespace  string         `json:"subject_namespace"`
	SubjectValue      string         `json:"subject_value"`
	DisplayName       string         `json:"display_name"`
	Description       string         `json:"description,omitempty"`
	// PinnedMember is a reconnect's pinned incarnation.
	PinnedMember *PinnedMember `json:"pinned_member,omitempty"`
	// ConnectorBuild is the build of an external connector, reported at
	// attach. A managed route runs this server's build and never sends it.
	ConnectorBuild *ConnectorBuildReport `json:"connector_build,omitempty"`
}

// ConnectorBuildReport is {revision, dirty} from internal/buildinfo.
type ConnectorBuildReport struct {
	Revision string `json:"revision"`
	Dirty    *bool  `json:"dirty"`
}

type PinnedMember struct {
	MemberID string `json:"member_id"`
}

type sessionDocument struct {
	ID              string `json:"id"`
	Role            string `json:"role"`
	ActingMemberID  string `json:"acting_member_id,omitempty"`
	ActingServiceID string `json:"acting_service_id,omitempty"`
	ExpiresAt       string `json:"expires_at"`
}

type operatorBootstrapResponse struct {
	SessionHandle        string          `json:"session_handle"`
	ConnectionID         string          `json:"connection_id"`
	ConnectorProtocol    int             `json:"connector_protocol"`
	MinConnectorProtocol int             `json:"min_connector_protocol"`
	Session              sessionDocument `json:"session"`
	Member               *memberDocument `json:"member,omitempty"`
}

type agentBootstrapResponse struct {
	RoomInstructions     roomInstructionsDocument `json:"room_instructions"`
	SessionHandle        string                   `json:"session_handle"`
	ConnectionID         string                   `json:"connection_id"`
	ConnectorProtocol    int                      `json:"connector_protocol"`
	MinConnectorProtocol int                      `json:"min_connector_protocol"`
	Session              sessionDocument          `json:"session"`
	Member               memberDocument           `json:"member"`
	ChannelIDs           []string                 `json:"channel_ids"`
	Instructions         []instructionDocument    `json:"instructions"`
	Settings             settings.Snapshot        `json:"settings"`
}

func (server *Server) operatorBootstrap(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	var body OperatorBootstrapRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if refusal, refused := protocolRefusal(int(body.ConnectorProtocol)); refused {
		writeError(writer, refusal)
		return
	}
	if request.URL.RawQuery != "" || body.AttachHuman == nil {
		writeError(writer, invalidRequest(errors.New("attach_human is required and query parameters are not accepted")))
		return
	}
	var keys []session.HumanKey
	if body.Client != nil || body.Tab != nil {
		var client, tab string
		if body.Client == nil || body.Tab == nil || json.Unmarshal(body.Client, &client) != nil || json.Unmarshal(body.Tab, &tab) != nil || strings.TrimSpace(client) == "" || len(tab) != 32 || strings.Trim(tab, "0123456789abcdef") != "" {
			writeError(writer, invalidRequest(errors.New("client and tab must be provided together; tab must be 32 lowercase hexadecimal characters")))
			return
		}
		keys = []session.HumanKey{{Client: client, Tab: tab}}
	}
	issued, err := server.repository.IssueOperatorSession(request.Context(), *body.AttachHuman, keys...)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	response := operatorBootstrapResponse{
		SessionHandle: string(issued.Handle), ConnectionID: issued.Session.ConnectionID, Session: sessionToDocument(issued.Session),
		ConnectorProtocol: connectorprotocol.Current(), MinConnectorProtocol: connectorprotocol.Minimum(),
	}
	if issued.Session.ActingMemberID != "" {
		member, err := server.repository.GetMember(request.Context(), issued.Session.ActingMemberID)
		if err != nil {
			_, _ = server.repository.CloseSession(request.Context(), issued.Handle)
			writeError(writer, mapError(err))
			return
		}
		document := memberToDocument(member)
		response.Member = &document
	}
	server.observeOperatorPeer(request, issued.Session)
	server.onPresenceChanged()
	writeJSON(writer, http.StatusCreated, response)
}

func (server *Server) agentBootstrapHandler(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	var body AgentBootstrapRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if refusal, refused := protocolRefusal(int(body.ConnectorProtocol)); refused {
		writeError(writer, refusal)
		return
	}
	if ValidateAgentBootstrapIdentity(body) != nil ||
		strings.TrimSpace(body.SubjectValue) == "" || len(body.SubjectValue) > 1024 ||
		validateDisplayMetadata(body.DisplayName, body.Description) != nil {
		writeError(writer, invalidRequest(errors.New("invalid agent bootstrap metadata")))
		return
	}
	var pinned *chat.PinnedMember
	if body.PinnedMember != nil {
		if identity.Validate(body.PinnedMember.MemberID, "mem") != nil {
			writeError(writer, invalidRequest(errors.New("invalid pinned_member")))
			return
		}
		pinned = &chat.PinnedMember{MemberID: body.PinnedMember.MemberID}
	}
	var connectorBuild *buildinfo.Identity
	if body.ConnectorBuild != nil {
		report := body.ConnectorBuild
		if report.Dirty == nil || !validBuildRevision(report.Revision) {
			writeError(writer, invalidRequest(errors.New("invalid connector_build")))
			return
		}
		connectorBuild = &buildinfo.Identity{Revision: report.Revision, Dirty: *report.Dirty}
	}
	issueAttempted := false
	attachment, err := server.agentBootstrap.AdmitAgentBootstrap(request.Context(), body, func() (chat.AgentAttachment, error) {
		issueAttempted = true
		sessionRequest := chat.AgentSessionRequest{
			Subject:     chat.AgentSubject{Namespace: body.SubjectNamespace, Value: body.SubjectValue},
			DisplayName: body.DisplayName, Description: body.Description,
			AdapterID: body.AdapterID, AdapterVersion: body.AdapterVersion,
			PinnedMember: pinned, ConnectorBuild: connectorBuild,
		}
		return server.repository.ReattachAgentSession(request.Context(), sessionRequest)
	})
	if err != nil {
		if issueAttempted && errors.Is(err, chat.ErrMemberDismissed) {
			writeError(writer, apiError{Status: http.StatusForbidden, Code: "forbidden", Message: connectorprotocol.RemovedAgentMessage})
			return
		}
		if !issueAttempted && !errors.Is(err, chat.ErrForbidden) {
			writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "an internal server error occurred"})
		} else if errors.Is(err, chat.ErrForbidden) {
			writeError(writer, mapError(err))
		} else {
			writeError(writer, mapError(err))
		}
		return
	}
	response := agentBootstrapResponse{
		RoomInstructions:  roomInstructionsToDocument(attachment.RoomInstructions),
		SessionHandle:     string(attachment.Issued.Handle),
		ConnectionID:      attachment.Issued.Session.ConnectionID,
		ConnectorProtocol: connectorprotocol.Current(), MinConnectorProtocol: connectorprotocol.Minimum(),
		Session:      sessionToDocument(attachment.Issued.Session),
		Member:       memberToDocument(attachment.Member),
		ChannelIDs:   nonNilStrings(attachment.ChannelIDs),
		Instructions: instructionsToDocuments(attachment.Instructions),
		Settings:     server.settingsSnapshotFor(attachment.Member.ID),
	}
	server.onPresenceChanged()
	writeJSON(writer, http.StatusCreated, response)
}

type agentJoinRequest struct {
	ConnectorProtocol protocolNumber `json:"connector_protocol"`
	AdapterID         string         `json:"adapter_id"`
	AdapterVersion    string         `json:"adapter_version"`
	SubjectNamespace  string         `json:"subject_namespace"`
	SubjectValue      string         `json:"subject_value"`
	DisplayName       string         `json:"display_name"`
	Description       string         `json:"description,omitempty"`
	IdempotencyKey    string         `json:"idempotency_key"`
}

// agentJoinResponse carries no member for refused_dismissed: the subject has
// only retired rows and no member was admitted for this key.
type agentJoinResponse struct {
	ConnectorProtocol    int                       `json:"connector_protocol"`
	MinConnectorProtocol int                       `json:"min_connector_protocol"`
	RoomInstructions     *roomInstructionsDocument `json:"room_instructions"`
	Outcome              string                    `json:"outcome"`
	Replayed             bool                      `json:"replayed"`
	Member               *memberDocument           `json:"member"`
	EnrollmentRevision   *int64                    `json:"enrollment_revision"`
}

// agentJoinHandler records an explicit BYOC enrollment. It never issues a
// session or returns a bearer handle; the connector then reattaches through
// the ordinary bootstrap route.
func (server *Server) agentJoinHandler(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	if !server.requireReady(writer) {
		return
	}
	var body agentJoinRequest
	if err := decodeStrict(request, &body); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if refusal, refused := protocolRefusal(int(body.ConnectorProtocol)); refused {
		writeError(writer, refusal)
		return
	}
	identity := AgentBootstrapRequest{
		ConnectorProtocol: body.ConnectorProtocol,
		AdapterID:         body.AdapterID, AdapterVersion: body.AdapterVersion,
		SubjectNamespace: body.SubjectNamespace, SubjectValue: body.SubjectValue,
		DisplayName: body.DisplayName, Description: body.Description,
	}
	if ValidateAgentBootstrapIdentity(identity) != nil ||
		strings.TrimSpace(body.SubjectValue) == "" || len(body.SubjectValue) > 1024 ||
		validateDisplayMetadata(body.DisplayName, body.Description) != nil {
		writeError(writer, invalidRequest(errors.New("invalid agent join metadata")))
		return
	}
	var result chat.JoinResult
	err := server.agentBootstrap.AdmitAgentEnrollment(request.Context(), identity, func() error {
		var enrollErr error
		result, enrollErr = server.repository.EnrollAgent(request.Context(), chat.JoinRequest{
			Subject:     chat.AgentSubject{Namespace: body.SubjectNamespace, Value: body.SubjectValue},
			DisplayName: body.DisplayName, Description: body.Description,
			AdapterID: body.AdapterID, AdapterVersion: body.AdapterVersion,
			IdempotencyKey: body.IdempotencyKey,
		})
		return enrollErr
	})
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	response := agentJoinResponse{Outcome: string(result.Outcome), Replayed: result.Replayed,
		ConnectorProtocol: connectorprotocol.Current(), MinConnectorProtocol: connectorprotocol.Minimum()}
	if result.RoomInstructions != nil {
		policy := roomInstructionsToDocument(*result.RoomInstructions)
		response.RoomInstructions = &policy
	}
	if result.Outcome != chat.JoinRefusedDismissed {
		member := memberToDocument(result.Member)
		revision := result.EnrollmentRevision
		response.Member, response.EnrollmentRevision = &member, &revision
	}
	writeJSON(writer, http.StatusOK, response)
}

func (server *Server) heartbeat(writer http.ResponseWriter, request *http.Request) {
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	snapshot, err := server.repository.Heartbeat(request.Context(), credential)
	if err != nil {
		server.onPresenceChanged()
		writeError(writer, mapError(err))
		return
	}
	server.observeOperatorPeer(request, snapshot)
	setExpiryHeader(writer, snapshot)
	writeJSON(writer, http.StatusOK, map[string]any{"session": sessionToDocument(snapshot)})
}

func (server *Server) closeSession(writer http.ResponseWriter, request *http.Request) {
	if !server.requireReady(writer) {
		return
	}
	if request.URL.RawQuery != "" {
		writeError(writer, invalidRequest(errors.New("query parameters are not accepted by this route")))
		return
	}
	if err := requireEmptyBody(request); err != nil {
		writeError(writer, invalidRequest(err))
		return
	}
	credential, err := session.ParseAuthorizationHeader(request.Header)
	if err != nil {
		writeError(writer, mapError(err))
		return
	}
	if _, err := server.repository.CloseSession(request.Context(), credential); err != nil {
		writeError(writer, mapError(err))
		return
	}
	server.onPresenceChanged()
	writer.WriteHeader(http.StatusNoContent)
}

func (server *Server) requireReady(writer http.ResponseWriter) bool {
	if server.ready() {
		return true
	}
	writeError(writer, apiError{Status: http.StatusServiceUnavailable, Code: "server_stopping", Message: "server is not ready"})
	return false
}

// Cleanup may finish after drain lowers readiness, but never during startup.
func (server *Server) requireCleanupReady(writer http.ResponseWriter) bool {
	if server.repository.IsDraining() {
		return true
	}
	return server.requireReady(writer)
}

func sessionToDocument(value session.Session) sessionDocument {
	return sessionDocument{
		ID: value.ID, Role: string(value.Role), ActingMemberID: value.ActingMemberID, ActingServiceID: value.ActingServiceID,
		ExpiresAt: value.ExpiresAt.UTC().Format(rfc3339Nano),
	}
}

func setExpiryHeader(writer http.ResponseWriter, value session.Session) {
	writer.Header().Set("Teamup-Session-Expires-At", value.ExpiresAt.UTC().Format(rfc3339Nano))
}

func decodeStrict(request *http.Request, target any) error {
	return decodeStrictLimit(request, target, maxRequestBodyBytes)
}

func decodeStrictRequired(request *http.Request, target any, maximum int64, required ...string) error {
	data, err := io.ReadAll(io.LimitReader(request.Body, maximum+1))
	if err != nil {
		return errors.New("could not read request body")
	}
	if int64(len(data)) > maximum {
		return errBodyTooLarge
	}
	request.Body = io.NopCloser(bytes.NewReader(data))
	if err := decodeStrictLimit(request, target, maximum); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("%s is required", name)
		}
	}
	return nil
}

func decodeStrictLimit(request *http.Request, target any, maximum int64) error {
	return decodeStrictReader(request.Header.Get("Content-Type"), request.Body, target, maximum)
}

// decodeStrictReader applies the strict JSON rules to one body: a JSON
// Content-Type, at most maximum bytes, valid UTF-8, no duplicate or unknown
// names and no trailing value.
func decodeStrictReader(contentType string, body io.Reader, target any, maximum int64) error {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		return errors.New("Content-Type must be application/json")
	}
	data, err := io.ReadAll(io.LimitReader(body, maximum+1))
	if err != nil {
		return errors.New("could not read request body")
	}
	if int64(len(data)) > maximum {
		return errBodyTooLarge
	}
	if !utf8.Valid(data) {
		return errors.New("request body is not valid UTF-8")
	}
	if err := rejectDuplicateObjectNames(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid JSON request: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body contains trailing JSON")
	}
	return nil
}

func requireEmptyBody(request *http.Request) error {
	data, err := io.ReadAll(io.LimitReader(request.Body, maxRequestBodyBytes+1))
	if err != nil {
		return errors.New("could not read request body")
	}
	if len(data) > maxRequestBodyBytes {
		return errBodyTooLarge
	}
	if strings.TrimSpace(string(data)) != "" {
		return errors.New("request body must be empty")
	}
	return nil
}

func requireEmptyObjectOrBody(request *http.Request) error {
	data, err := io.ReadAll(io.LimitReader(request.Body, maxRequestBodyBytes+1))
	if err != nil {
		return errors.New("could not read request body")
	}
	if len(data) > maxRequestBodyBytes {
		return errBodyTooLarge
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	request.Body = io.NopCloser(bytes.NewReader(data))
	var body struct{}
	if err := decodeStrict(request, &body); err != nil {
		return err
	}
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return errors.New("body must be empty or an empty object")
	}
	return nil
}

func rejectDuplicateObjectNames(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var visit func() error
	visit = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]struct{}{}
			for decoder.More() {
				nameToken, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := nameToken.(string)
				if !ok {
					return errors.New("invalid JSON object member")
				}
				if _, duplicate := seen[name]; duplicate {
					return fmt.Errorf("duplicate JSON field %q", name)
				}
				seen[name] = struct{}{}
				if err := visit(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := visit(); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return errors.New("invalid JSON delimiter")
		}
	}
	if err := visit(); err != nil {
		return fmt.Errorf("invalid JSON request: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("request body contains trailing JSON")
	}
	return nil
}

var errBodyTooLarge = errors.New("request body is too large")

const rfc3339Nano = "2006-01-02T15:04:05.999999999Z07:00"

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// protocolRefusal turns a client protocol below the room's minimum into the
// teamup_updated refusal. The message stays the sentence every client shows;
// the numbers travel in details for diagnostics.
func protocolRefusal(client int) (apiError, bool) {
	err := connectorprotocol.Check(client)
	if err == nil {
		return apiError{}, false
	}
	var refused *connectorprotocol.RefusedError
	details := map[string]any{}
	if errors.As(err, &refused) {
		details["min_connector_protocol"], details["connector_protocol"] = refused.Minimum, refused.Current
	}
	return apiError{Status: http.StatusConflict, Code: "teamup_updated", Message: err.Error(), Details: details}, true
}

// maxProtocolNumber is the largest protocol a request may state: the largest
// integer a JSON number carries exactly. There is no other upper bound, since
// a client newer than the room is accepted.
const maxProtocolNumber = 1<<53 - 1

// protocolNumber is a request's connector_protocol. A missing field never reaches
// this decoder and reads as 0, an older client. An explicit null is not a number,
// so it is malformed like any value that is not a whole number from 0 to 2^53-1 and fails the decode, which answers 400 invalid_request naming the
// field.
type protocolNumber int

func (n *protocolNumber) UnmarshalJSON(data []byte) error {
	text := string(bytes.TrimSpace(data))
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 || value > maxProtocolNumber {
		return errors.New("connector_protocol must be a whole number from 0 to 9007199254740991")
	}
	*n = protocolNumber(value)
	return nil
}
