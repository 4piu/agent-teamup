package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type server struct {
	ledger      *ledger
	scenario    scenario
	input       io.Reader
	output      io.Writer
	mu          sync.Mutex
	initialized bool
	loaded      map[string]*loadedThread
	exit        func(int)
}

type loadedThread struct {
	persisted        *persistedThread
	writer           *writerLock
	cwd              string
	model            string
	effort           any
	sandbox          string
	approval         string
	explicitControls bool
	sessionSource    string
	mcp              *mcpProcess
	attached         bool
}

type initializeParams struct {
	ClientInfo   json.RawMessage `json:"clientInfo"`
	Capabilities json.RawMessage `json:"capabilities,omitempty"`
}

type threadStartParams struct {
	AllowProviderModelFallback bool            `json:"allowProviderModelFallback,omitempty"`
	ApprovalPolicy             json.RawMessage `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer          json.RawMessage `json:"approvalsReviewer,omitempty"`
	BaseInstructions           *string         `json:"baseInstructions,omitempty"`
	Config                     json.RawMessage `json:"config,omitempty"`
	CWD                        *string         `json:"cwd,omitempty"`
	DeveloperInstructions      *string         `json:"developerInstructions,omitempty"`
	DynamicTools               json.RawMessage `json:"dynamicTools,omitempty"`
	Environments               json.RawMessage `json:"environments,omitempty"`
	Ephemeral                  *bool           `json:"ephemeral,omitempty"`
	ExperimentalRawEvents      bool            `json:"experimentalRawEvents,omitempty"`
	HistoryMode                json.RawMessage `json:"historyMode,omitempty"`
	Model                      *string         `json:"model,omitempty"`
	ModelProvider              *string         `json:"modelProvider,omitempty"`
	MultiAgentMode             json.RawMessage `json:"multiAgentMode,omitempty"`
	Permissions                *string         `json:"permissions,omitempty"`
	Personality                json.RawMessage `json:"personality,omitempty"`
	ProjectID                  *string         `json:"projectId,omitempty"`
	RuntimeWorkspaceRoots      json.RawMessage `json:"runtimeWorkspaceRoots,omitempty"`
	Sandbox                    json.RawMessage `json:"sandbox,omitempty"`
	SelectedCapabilityRoots    json.RawMessage `json:"selectedCapabilityRoots,omitempty"`
	ServiceName                *string         `json:"serviceName,omitempty"`
	ServiceTier                *string         `json:"serviceTier,omitempty"`
	SessionStartSource         *string         `json:"sessionStartSource,omitempty"`
	ThreadSource               json.RawMessage `json:"threadSource,omitempty"`
	MockExperimentalField      *string         `json:"mockExperimentalField,omitempty"`
}

type threadResumeParams struct {
	ThreadID              string          `json:"threadId"`
	ApprovalPolicy        json.RawMessage `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     json.RawMessage `json:"approvalsReviewer,omitempty"`
	BaseInstructions      *string         `json:"baseInstructions,omitempty"`
	Config                json.RawMessage `json:"config,omitempty"`
	CWD                   *string         `json:"cwd,omitempty"`
	DeveloperInstructions *string         `json:"developerInstructions,omitempty"`
	ExcludeTurns          bool            `json:"excludeTurns,omitempty"`
	History               json.RawMessage `json:"history,omitempty"`
	InitialTurnsPage      json.RawMessage `json:"initialTurnsPage,omitempty"`
	Model                 *string         `json:"model,omitempty"`
	ModelProvider         *string         `json:"modelProvider,omitempty"`
	Path                  *string         `json:"path,omitempty"`
	Permissions           *string         `json:"permissions,omitempty"`
	Personality           json.RawMessage `json:"personality,omitempty"`
	RuntimeWorkspaceRoots json.RawMessage `json:"runtimeWorkspaceRoots,omitempty"`
	Sandbox               json.RawMessage `json:"sandbox,omitempty"`
	ServiceTier           *string         `json:"serviceTier,omitempty"`
}

type threadReadParams struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns,omitempty"`
}

type turnStartParams struct {
	ThreadID                   string            `json:"threadId"`
	Input                      []json.RawMessage `json:"input"`
	ClientUserMessageID        *string           `json:"clientUserMessageId,omitempty"`
	AdditionalContext          json.RawMessage   `json:"additionalContext,omitempty"`
	ApprovalPolicy             json.RawMessage   `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer          json.RawMessage   `json:"approvalsReviewer,omitempty"`
	CollaborationMode          json.RawMessage   `json:"collaborationMode,omitempty"`
	CWD                        *string           `json:"cwd,omitempty"`
	CyberAccessProgram         json.RawMessage   `json:"cyberAccessProgram,omitempty"`
	Effort                     json.RawMessage   `json:"effort,omitempty"`
	Environments               json.RawMessage   `json:"environments,omitempty"`
	Model                      *string           `json:"model,omitempty"`
	MultiAgentMode             json.RawMessage   `json:"multiAgentMode,omitempty"`
	OutputSchema               json.RawMessage   `json:"outputSchema,omitempty"`
	Permissions                *string           `json:"permissions,omitempty"`
	Personality                json.RawMessage   `json:"personality,omitempty"`
	ResponsesAPIClientMetadata map[string]string `json:"responsesapiClientMetadata,omitempty"`
	RuntimeWorkspaceRoots      json.RawMessage   `json:"runtimeWorkspaceRoots,omitempty"`
	SandboxPolicy              json.RawMessage   `json:"sandboxPolicy,omitempty"`
	ServiceTier                *string           `json:"serviceTier,omitempty"`
	ServiceTierForTurn         *string           `json:"serviceTierForTurn,omitempty"`
	Summary                    json.RawMessage   `json:"summary,omitempty"`
	ToolOutput                 json.RawMessage   `json:"toolOutput,omitempty"`
	TurnTrigger                *string           `json:"turnTrigger,omitempty"`
}

func newServer(ledger *ledger, scenario scenario, input io.Reader, output io.Writer) *server {
	return &server{ledger: ledger, scenario: scenario, input: input, output: output,
		loaded: make(map[string]*loadedThread), exit: os.Exit}
}

func (s *server) run() error {
	defer s.close()
	scanner := bufio.NewScanner(s.input)
	scanner.Buffer(make([]byte, 4096), maxProtocolLine)
	for scanner.Scan() {
		request, err := decodeRequest(scanner.Bytes())
		if err != nil {
			if writeErr := s.write(response{ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error"}}); writeErr != nil {
				return writeErr
			}
			continue
		}
		if len(request.ID) == 0 {
			continue
		}
		if err := s.handle(request); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *server) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, thread := range s.loaded {
		thread.mcp.close()
		thread.writer.close()
	}
	s.loaded = make(map[string]*loadedThread)
}

func (s *server) handle(request request) error {
	if request.Method == "initialize" {
		return s.initialize(request)
	}
	if !s.initialized {
		return s.writeError(request.ID, -32002, "server is not initialized")
	}
	occurrence, err := s.ledger.recordRequest(request.Method)
	if err != nil {
		return err
	}
	action := s.scenario.action(request.Method, occurrence)
	switch request.Method {
	case "hooks/list":
		return s.hooksList(request, action)
	case "account/read":
		return s.accountRead(request, action)
	case "model/list":
		return s.modelList(request, action)
	case "thread/start":
		return s.threadStart(request, action)
	case "thread/resume":
		return s.threadResume(request, action)
	case "thread/read":
		return s.threadRead(request, action)
	case "turn/start":
		return s.turnStart(request, action)
	default:
		return s.writeError(request.ID, -32601, "method not found")
	}
}

func (s *server) hooksList(request request, action string) error {
	var params struct {
		CWDs []string `json:"cwds"`
	}
	if err := decodeParams(request.Params, &params); err != nil || len(params.CWDs) != 1 || !filepath.IsAbs(params.CWDs[0]) {
		return s.writeError(request.ID, -32602, "invalid hooks/list params")
	}
	if action == "error" {
		return s.injectedError(request.ID, request.Method)
	}
	trust := "trusted"
	enabled := true
	if action == "untrusted" {
		trust = "untrusted"
	}
	if action == "disabled" {
		enabled = false
	}
	hook := map[string]any{
		"key": "fixture-teamup", "currentHash": "fixture", "displayOrder": 1,
		"enabled": enabled, "eventName": "sessionStart", "handlerType": "mcpTool",
		"server": "teamup", "tool": "attach", "matcher": "^(startup|resume|clear|compact)$",
		"source": "project", "sourcePath": filepath.Join(params.CWDs[0], ".codex", "hooks.json"),
		"timeoutSec": 30, "trustStatus": trust, "isManaged": false,
	}
	if action == "duplicate" {
		return s.writeResult(request.ID, map[string]any{"data": []any{map[string]any{"cwd": params.CWDs[0], "errors": []any{}, "warnings": []any{}, "hooks": []any{hook, hook}}}})
	}
	return s.writeResult(request.ID, map[string]any{"data": []any{map[string]any{"cwd": params.CWDs[0], "errors": []any{}, "warnings": []any{}, "hooks": []any{hook}}}})
}

func (s *server) accountRead(request request, action string) error {
	var params struct {
		RefreshToken bool `json:"refreshToken"`
	}
	if err := decodeParams(request.Params, &params); err != nil {
		return s.writeError(request.ID, -32602, "invalid account/read params")
	}
	if action == "error" {
		return s.injectedError(request.ID, request.Method)
	}
	if action == "missing" {
		return s.writeResult(request.ID, map[string]any{"account": nil, "requiresOpenaiAuth": true})
	}
	return s.writeResult(request.ID, map[string]any{"account": map[string]any{"type": "chatgpt", "email": "fixture@example.invalid", "planType": "plus"}, "requiresOpenaiAuth": true})
}

func (s *server) modelList(request request, action string) error {
	var params struct {
		Cursor        *string `json:"cursor"`
		IncludeHidden *bool   `json:"includeHidden"`
		Limit         *uint32 `json:"limit"`
	}
	if err := decodeParams(request.Params, &params); err != nil || params.IncludeHidden == nil || !*params.IncludeHidden || params.Limit == nil || *params.Limit == 0 {
		return s.writeError(request.ID, -32602, "invalid model/list params")
	}
	if action == "error" {
		return s.injectedError(request.ID, request.Method)
	}
	model := "fixture-model"
	effort := "low"
	if action == "model_missing" {
		model = "other-model"
	}
	if action == "effort_missing" {
		effort = "high"
	}
	return s.writeResult(request.ID, map[string]any{"data": []any{map[string]any{
		"id": model, "model": model, "displayName": model, "description": "fixture",
		"hidden": false, "isDefault": true, "defaultReasoningEffort": effort,
		"supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": effort, "description": "fixture"}},
	}}, "nextCursor": nil})
}

func (s *server) initialize(request request) error {
	var params initializeParams
	if err := decodeParams(request.Params, &params); err != nil || len(params.ClientInfo) == 0 {
		return s.writeError(request.ID, -32602, "invalid initialize params")
	}
	s.initialized = true
	return s.writeResult(request.ID, map[string]any{
		"userAgent":      "teamup-fixture-codex-app-server/0.153.4",
		"platformFamily": "unix", "platformOs": "linux", "codexHome": s.ledger.dir,
	})
}

func (s *server) threadStart(request request, action string) error {
	var params threadStartParams
	if err := decodeParams(request.Params, &params); err != nil {
		return s.writeError(request.ID, -32602, "invalid thread/start params")
	}
	if action == "error_before_effect" {
		return s.injectedError(request.ID, request.Method)
	}
	if action == "invalid_params" {
		return s.writeError(request.ID, -32602, "fixture injected invalid params")
	}
	if action == "exit_before_effect" {
		return s.exitNow()
	}
	sandbox, err := decodeSandboxMode(params.Sandbox)
	if err != nil {
		return s.writeError(request.ID, -32602, "sandbox must be a SandboxMode string")
	}
	cwd := pointerValue(params.CWD, s.ledger.dir)
	if !filepath.IsAbs(cwd) {
		return s.writeError(request.ID, -32602, "cwd must be absolute")
	}
	model := pointerValue(params.Model, "fixture-model")
	effort := configString(params.Config, "model_reasoning_effort")
	approval, err := decodeApprovalPolicy(params.ApprovalPolicy)
	if err != nil {
		return s.writeError(request.ID, -32602, "approvalPolicy must be an AskForApproval string")
	}
	explicitControls := params.Model != nil && effort != "" && sandbox != "" && approval != ""
	if sandbox == "" {
		sandbox = "danger-full-access"
	}
	if approval == "" {
		approval = "never"
	}
	source := pointerValue(params.SessionStartSource, "")
	event, err := s.ledger.append(ledgerEvent{Kind: "thread_started", CWD: cwd, Model: model, StartSource: source})
	if err != nil {
		return err
	}
	lock, err := s.ledger.acquireWriter(event.ThreadID)
	if err != nil {
		return err
	}
	thread := &loadedThread{persisted: &persistedThread{ID: event.ThreadID, CreatedAt: event.Sequence,
		CWD: cwd, Model: model}, writer: lock, cwd: cwd, model: model, effort: nullableAny(effort), sandbox: sandbox, approval: approval, explicitControls: explicitControls, sessionSource: "startup"}
	s.loaded[event.ThreadID] = thread
	if err = writeCodexSessionMetadata(event.ThreadID); err != nil {
		return err
	}
	thread.mcp, err = launchTeamupMCP(params.Config)
	if err != nil {
		return err
	}
	if action == "exit_after_effect" {
		return s.exitNow()
	}
	projection := s.threadProjection(thread, false, false)
	if err := s.writeResult(request.ID, s.controllerResult(projection, thread)); err != nil {
		return err
	}
	return s.notify("thread/started", map[string]any{"thread": projection})
}

func (s *server) threadResume(request request, action string) error {
	var params threadResumeParams
	if err := decodeParams(request.Params, &params); err != nil || !canonicalID.MatchString(params.ThreadID) ||
		rawPresent(params.History) || (params.Path != nil && *params.Path != "") {
		return s.writeError(request.ID, -32602, "exact threadId resume is required")
	}
	if action == "error_before_effect" {
		return s.injectedError(request.ID, request.Method)
	}
	if action == "invalid_params" {
		return s.writeError(request.ID, -32602, "fixture injected invalid params")
	}
	if action == "exit_before_effect" {
		return s.exitNow()
	}
	if action == "busy" {
		return s.writeError(request.ID, -32600, errWriterBusy.Error())
	}
	sandbox, err := decodeSandboxMode(params.Sandbox)
	if err != nil {
		return s.writeError(request.ID, -32602, "sandbox must be a SandboxMode string")
	}
	effort := configString(params.Config, "model_reasoning_effort")
	approval, err := decodeApprovalPolicy(params.ApprovalPolicy)
	if err != nil {
		return s.writeError(request.ID, -32602, "approvalPolicy must be an AskForApproval string")
	}
	if existing := s.loaded[params.ThreadID]; existing != nil {
		projection := s.threadProjection(existing, !params.ExcludeTurns, false)
		return s.writeResult(request.ID, s.controllerResult(projection, existing))
	}
	threads, err := s.ledger.threads()
	if err != nil {
		return err
	}
	persisted := threads[params.ThreadID]
	if persisted == nil || !persisted.Durable {
		return s.writeError(request.ID, -32600, "thread not found")
	}
	lock, err := s.ledger.acquireWriter(params.ThreadID)
	if errors.Is(err, errWriterBusy) {
		return s.writeError(request.ID, -32600, errWriterBusy.Error())
	}
	if err != nil {
		return err
	}
	cwd := pointerValue(params.CWD, persisted.CWD)
	model := pointerValue(params.Model, persisted.Model)
	explicitControls := params.Model != nil && effort != "" && sandbox != "" && approval != ""
	if sandbox == "" {
		sandbox = "danger-full-access"
	}
	if approval == "" {
		approval = "never"
	}
	thread := &loadedThread{persisted: persisted, writer: lock, cwd: cwd, model: model, effort: nullableAny(effort), sandbox: sandbox, approval: approval, explicitControls: explicitControls, sessionSource: "resume"}
	s.loaded[params.ThreadID] = thread
	thread.mcp, err = launchTeamupMCP(params.Config)
	if err != nil {
		return err
	}
	if _, err := s.ledger.append(ledgerEvent{Kind: "thread_resumed", Method: request.Method, ThreadID: params.ThreadID, CWD: cwd, Model: model}); err != nil {
		return err
	}
	if action == "exit_after_load" {
		return s.exitNow()
	}
	projection := s.threadProjection(thread, !params.ExcludeTurns, false)
	if err := s.writeResult(request.ID, s.controllerResult(projection, thread)); err != nil {
		return err
	}
	return s.notify("thread/started", map[string]any{"thread": s.threadProjection(thread, false, false)})
}

func (s *server) threadRead(request request, action string) error {
	var params threadReadParams
	if err := decodeParams(request.Params, &params); err != nil || !canonicalID.MatchString(params.ThreadID) {
		return s.writeError(request.ID, -32602, "invalid thread/read params")
	}
	if action == "error" {
		return s.injectedError(request.ID, request.Method)
	}
	if action == "exit_before_response" {
		return s.exitNow()
	}
	if loaded := s.loaded[params.ThreadID]; loaded != nil {
		active := activeTurn(loaded.persisted)
		if action == "complete_before_response" && active != nil {
			if err := s.completeTurn(loaded, active); err != nil {
				return err
			}
		}
		projection := s.threadProjection(loaded, params.IncludeTurns, action == "not_loaded")
		if err := s.writeResult(request.ID, map[string]any{"thread": projection}); err != nil {
			return err
		}
		if action == "complete_after_response" && active != nil {
			if err := s.completeTurn(loaded, active); err != nil {
				return err
			}
			return s.notify("turn/completed", map[string]any{"threadId": params.ThreadID, "turn": turnProjection(*active)})
		}
		return nil
	}
	threads, err := s.ledger.threads()
	if err != nil {
		return err
	}
	persisted := threads[params.ThreadID]
	if persisted == nil || !persisted.Durable {
		return s.writeError(request.ID, -32600, "thread not found")
	}
	thread := &loadedThread{persisted: persisted, cwd: persisted.CWD, model: persisted.Model}
	return s.writeResult(request.ID, map[string]any{"thread": s.threadProjection(thread, params.IncludeTurns, true)})
}

func (s *server) turnStart(request request, action string) error {
	var params turnStartParams
	if err := decodeParams(request.Params, &params); err != nil || !canonicalID.MatchString(params.ThreadID) || len(params.Input) == 0 {
		return s.writeError(request.ID, -32602, "invalid turn/start params")
	}
	thread := s.loaded[params.ThreadID]
	if thread == nil {
		return s.writeError(request.ID, -32600, "thread not loaded")
	}
	if thread.mcp != nil && !thread.attached {
		attachCtx, cancelAttach := context.WithTimeout(context.Background(), 10*time.Second)
		attachErr := thread.mcp.attach(attachCtx, params.ThreadID, thread.sessionSource)
		cancelAttach()
		if attachErr != nil {
			_, _ = s.ledger.append(ledgerEvent{Kind: "mcp_attach_failed", ThreadID: params.ThreadID, Failure: attachErr.Error()})
			return s.writeError(request.ID, -32600, "fixture SessionStart attach failed")
		}
		thread.attached = true
	}
	if activeTurn(thread.persisted) != nil {
		return s.writeError(request.ID, -32600, "thread already has an active turn")
	}
	policy, err := decodeSandboxPolicy(params.SandboxPolicy)
	if err != nil {
		return s.writeError(request.ID, -32602, "sandboxPolicy must be a tagged SandboxPolicy object")
	}
	if policy != "" && policy != sandboxType(thread.sandbox) {
		return s.writeError(request.ID, -32602, "sandboxPolicy differs from loaded controller")
	}
	if thread.explicitControls {
		approval, approvalErr := decodeApprovalPolicy(params.ApprovalPolicy)
		effort := rawString(params.Effort, "")
		loadedEffort, _ := thread.effort.(string)
		if approvalErr != nil || approval != thread.approval || params.Model == nil || *params.Model != thread.model || effort != loadedEffort || policy == "" {
			return s.writeError(request.ID, -32602, "explicit controller controls are required on onboarding")
		}
	}
	if action == "fail_before_effect" {
		return s.injectedError(request.ID, request.Method)
	}
	if action == "invalid_params" {
		return s.writeError(request.ID, -32602, "fixture injected invalid params")
	}
	if action == "exit_before_effect" {
		return s.exitNow()
	}
	correlation := pointerValue(params.ClientUserMessageID, "")
	accepted, err := s.ledger.append(ledgerEvent{Kind: "turn_accepted", Method: request.Method,
		ThreadID: params.ThreadID, CorrelationID: correlation})
	if err != nil {
		return err
	}
	turn := persistedTurn{ID: accepted.TurnID, CorrelationID: correlation}
	thread.persisted.Turns = append(thread.persisted.Turns, turn)
	if action == "exit_after_accept" {
		return s.exitNow()
	}
	if action == "accept_nondurable" {
		return s.writeResult(request.ID, map[string]any{"turn": turnProjection(turn)})
	}
	if _, err := s.ledger.append(ledgerEvent{Kind: "turn_durable", ThreadID: params.ThreadID,
		TurnID: accepted.TurnID, CorrelationID: correlation, Input: params.Input}); err != nil {
		return err
	}
	last := &thread.persisted.Turns[len(thread.persisted.Turns)-1]
	last.Durable = true
	last.Input = append([]json.RawMessage(nil), params.Input...)
	thread.persisted.Durable = true
	if action == "exit_after_durable" {
		return s.exitNow()
	}
	if action == "complete_lost_response" {
		if err := s.completeTurn(thread, last); err != nil {
			return err
		}
		return s.exitNow()
	}
	if err := s.writeResult(request.ID, map[string]any{"turn": turnProjection(*last)}); err != nil {
		return err
	}
	if err := s.notify("turn/started", map[string]any{"threadId": params.ThreadID, "turn": turnProjection(*last)}); err != nil {
		return err
	}
	item := userItem(*last)
	if err := s.notify("item/started", map[string]any{"threadId": params.ThreadID, "turnId": last.ID, "item": item, "startedAtMs": int64(1700000000000) + accepted.Sequence}); err != nil {
		return err
	}
	if action == "durable_working" {
		if _, err := s.ledger.append(ledgerEvent{Kind: "turn_working", ThreadID: params.ThreadID, TurnID: last.ID, CorrelationID: correlation}); err != nil {
			return err
		}
		return nil
	}
	if err := s.notify("item/completed", map[string]any{"threadId": params.ThreadID, "turnId": last.ID, "item": item, "completedAtMs": int64(1700000000000) + accepted.Sequence}); err != nil {
		return err
	}
	if err := s.completeTurn(thread, last); err != nil {
		return err
	}
	return s.notify("turn/completed", map[string]any{"threadId": params.ThreadID, "turn": turnProjection(*last)})
}

func (s *server) completeTurn(thread *loadedThread, turn *persistedTurn) error {
	if _, err := s.ledger.append(ledgerEvent{Kind: "turn_completed", ThreadID: thread.persisted.ID, TurnID: turn.ID}); err != nil {
		return err
	}
	turn.Completed = true
	return nil
}

func (s *server) controllerResult(thread map[string]any, loaded *loadedThread) map[string]any {
	return map[string]any{
		"thread": thread, "model": loaded.model, "modelProvider": "fixture",
		"cwd": loaded.cwd, "approvalPolicy": loaded.approval, "approvalsReviewer": "user",
		"sandbox": map[string]any{"type": sandboxType(loaded.sandbox)}, "reasoningEffort": loaded.effort,
	}
}

func (s *server) threadProjection(thread *loadedThread, includeTurns, forceNotLoaded bool) map[string]any {
	status := map[string]any{"type": "idle"}
	if forceNotLoaded || thread.writer == nil {
		status = map[string]any{"type": "notLoaded"}
	} else if activeTurn(thread.persisted) != nil {
		status = map[string]any{"type": "active", "activeFlags": []any{}}
	}
	turns := []any{}
	if includeTurns {
		for _, turn := range thread.persisted.Turns {
			if turn.Durable {
				turns = append(turns, turnProjection(turn))
			}
		}
	}
	created := int64(1700000000) + thread.persisted.CreatedAt
	return map[string]any{
		"id": thread.persisted.ID, "sessionId": thread.persisted.ID, "source": "vscode",
		"cwd": thread.cwd, "cliVersion": "0.153.4", "createdAt": created, "updatedAt": created,
		"model": thread.model, "modelProvider": "fixture", "preview": "", "projectId": nil,
		"ephemeral": false, "status": status, "turns": turns,
	}
}

func turnProjection(turn persistedTurn) map[string]any {
	status := "inProgress"
	if turn.Completed {
		status = "completed"
	}
	items := []any{}
	if turn.Durable {
		items = append(items, userItem(turn))
	}
	return map[string]any{"id": turn.ID, "status": status, "items": items}
}

func userItem(turn persistedTurn) map[string]any {
	content := make([]any, 0, len(turn.Input))
	for _, raw := range turn.Input {
		var value any
		if json.Unmarshal(raw, &value) == nil {
			content = append(content, value)
		}
	}
	return map[string]any{"id": turn.ID + "-user", "type": "userMessage", "clientId": nullableString(turn.CorrelationID), "content": content}
}

func activeTurn(thread *persistedThread) *persistedTurn {
	for index := len(thread.Turns) - 1; index >= 0; index-- {
		if !thread.Turns[index].Completed {
			return &thread.Turns[index]
		}
	}
	return nil
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func pointerValue(pointer *string, fallback string) string {
	if pointer == nil {
		return fallback
	}
	return *pointer
}

func rawPresent(value json.RawMessage) bool {
	return len(value) != 0 && string(value) != "null"
}

func rawString(raw json.RawMessage, fallback string) string {
	if len(raw) == 0 || string(raw) == "null" {
		return fallback
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || value == "" {
		return fallback
	}
	return value
}

func decodeApprovalPolicy(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", errors.New("approval policy is not a string")
	}
	switch value {
	case "never", "on-request", "untrusted":
		return value, nil
	default:
		return "", errors.New("unknown approval policy")
	}
}

func decodeSandboxMode(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", errors.New("sandbox mode is not a string")
	}
	switch value {
	case "danger-full-access", "workspace-write", "read-only":
		return value, nil
	default:
		return "", errors.New("unknown sandbox mode")
	}
}

func decodeSandboxPolicy(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var value struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &value) != nil {
		return "", errors.New("sandbox policy is not an object")
	}
	switch value.Type {
	case "dangerFullAccess", "workspaceWrite", "readOnly", "externalSandbox":
		return value.Type, nil
	default:
		return "", errors.New("unknown sandbox policy")
	}
}
func configString(raw json.RawMessage, key string) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var values map[string]any
	if json.Unmarshal(raw, &values) != nil {
		return ""
	}
	value, _ := values[key].(string)
	return value
}
func nullableAny(value string) any {
	if value == "" {
		return nil
	}
	return value
}
func sandboxType(value string) string {
	switch value {
	case "workspace-write":
		return "workspaceWrite"
	case "read-only":
		return "readOnly"
	default:
		return "dangerFullAccess"
	}
}

func (s *server) injectedError(id json.RawMessage, method string) error {
	return s.writeError(id, -32001, "fixture injected generic failure for "+method)
}

func (s *server) exitNow() error {
	s.exit(86)
	return errors.New("fixture abrupt exit returned")
}

func (s *server) writeResult(id json.RawMessage, result any) error {
	return s.write(response{ID: id, Result: result})
}

func (s *server) writeError(id json.RawMessage, code int, message string) error {
	return s.write(response{ID: id, Error: &rpcError{Code: code, Message: message}})
}

func (s *server) notify(method string, params any) error {
	return s.write(notification{Method: method, Params: params})
}

func (s *server) write(value any) error {
	line, err := marshalLine(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.output.Write(line)
	return err
}

func (s *server) String() string {
	return fmt.Sprintf("fixture-codex-app-server(%s)", s.ledger.dir)
}
