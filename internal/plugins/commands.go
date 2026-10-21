package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/protocol/limits"
)

const (
	MaxServiceCommandJSONBytes = limits.MaxServiceCommandJSONBytes
	// MaxServiceCommandRequestBytes bounds the arguments a command is submitted
	// with: a text of at most max_message_bytes (never above its ceiling) that
	// JSON escapes to six bytes per byte, plus the fixed fields around it. Each
	// operation's own schema and decoder apply a tighter bound to what it
	// accepts; results keep MaxServiceCommandJSONBytes.
	MaxServiceCommandRequestBytes        = 6*settings.MaxMessageBytesCeiling + 64<<10
	MaxServiceCommandCorrelationBytes    = 256
	MaxServiceCommandTerminalCodeBytes   = 64
	MaxServiceCommandTerminalSummary     = 1024
	DefaultAcceptedCommandsPerService    = 128
	DefaultOutstandingCommandsPerProject = 4096
	defaultServiceCommandListLimit       = 100
	maxServiceCommandListLimit           = 100
)

var (
	ErrServiceCommandInvalid             = errors.New("invalid service command")
	ErrServiceCommandNotFound            = errors.New("service command was not found")
	ErrServiceCommandUnavailable         = errors.New("service operation is unavailable")
	ErrServiceCommandForbidden           = errors.New("service command is not authorized")
	ErrServiceCommandIdempotencyConflict = errors.New("service command idempotency key conflict")
	ErrServiceCommandStateConflict       = errors.New("service command state conflict")
	ErrServiceCommandResourceLimit       = errors.New("service command resource limit reached")
)

type ServiceCommandState string

const (
	ServiceCommandAccepted       ServiceCommandState = "accepted"
	ServiceCommandDispatched     ServiceCommandState = "dispatched"
	ServiceCommandCancelling     ServiceCommandState = "cancelling"
	ServiceCommandSucceeded      ServiceCommandState = "succeeded"
	ServiceCommandFailed         ServiceCommandState = "failed"
	ServiceCommandOutcomeUnknown ServiceCommandState = "outcome_unknown"
	ServiceCommandCancelled      ServiceCommandState = "cancelled"
	ServiceCommandForced         ServiceCommandState = "forced"
)

type ServiceCommand struct {
	CreationSequence   int64                `json:"creation_sequence"`
	AcceptedSequence   int64                `json:"accepted_sequence"`
	ID                 string               `json:"command_id"`
	ServiceID          string               `json:"service_id"`
	ServiceSessionID   string               `json:"-"`
	OperationID        string               `json:"operation_id"`
	OperationVersion   int                  `json:"operation_version"`
	Destructive        bool                 `json:"destructive"`
	Arguments          json.RawMessage      `json:"arguments"`
	RequesterRole      CallerRole           `json:"requester_role"`
	RequesterMemberID  string               `json:"requester_member_id,omitempty"`
	IdempotencyKey     string               `json:"idempotency_key"`
	CorrelationID      string               `json:"correlation_id,omitempty"`
	State              ServiceCommandState  `json:"state"`
	RequestOutcome     *ServiceCommandState `json:"request_outcome"`
	EffectEpoch        int64                `json:"-"`
	EffectCutoffReason string               `json:"-"`
	Revision           int64                `json:"revision"`
	CreatedAt          time.Time            `json:"created_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
	DispatchedAt       *time.Time           `json:"dispatched_at,omitempty"`
	TerminalAt         *time.Time           `json:"terminal_at,omitempty"`
	TerminalCode       string               `json:"terminal_code,omitempty"`
	TerminalSummary    string               `json:"terminal_summary,omitempty"`
	Result             json.RawMessage      `json:"result,omitempty"`
}

type SubmitServiceCommandRequest struct {
	OperationID      string          `json:"operation_id"`
	OperationVersion int             `json:"operation_version"`
	Arguments        json.RawMessage `json:"arguments"`
	IdempotencyKey   string          `json:"idempotency_key"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
}

type SubmitServiceCommandResult struct {
	Command  ServiceCommand `json:"command"`
	Replayed bool           `json:"replayed"`
}

type ReportServiceCommandRequest struct {
	ReportKey       string                `json:"report_key,omitempty"`
	Kind            string                `json:"kind,omitempty"`
	EffectAuthority *chat.EffectAuthority `json:"effect_authority,omitempty"`
	Outcome         ServiceCommandState   `json:"outcome"`
	Result          json.RawMessage       `json:"result,omitempty"`
	FailureCode     string                `json:"failure_code,omitempty"`
	FailureSummary  string                `json:"failure_summary,omitempty"`
	Evidence        json.RawMessage       `json:"evidence,omitempty"`
	Obligation      *CancelObligation     `json:"obligation,omitempty"`
}

type ServiceCommandReportReceipt struct {
	ReportKey   string `json:"report_key"`
	Application string `json:"application"`
	Replayed    bool   `json:"replayed"`
}
type ServiceCommandReportResult struct {
	Command ServiceCommand              `json:"command"`
	Report  ServiceCommandReportReceipt `json:"report"`
}

type ServiceCommandPage struct {
	Commands                   []ServiceCommand `json:"commands"`
	ThroughSequence            int64            `json:"through_sequence"`
	HasMore                    bool             `json:"has_more"`
	NextBeforeCreationSequence *int64           `json:"next_before_creation_sequence,omitempty"`
}

type ServiceCommandListOptions struct {
	AfterSequence, BeforeSequence int64
	Limit                         int
	Desc                          bool
}

type commandContract struct {
	serviceID        string
	serviceSessionID string
	operation        Operation
	resultSchema     json.RawMessage
	// callerRole is the resolved role the operation was matched for. The
	// admission transaction resolves it again and refuses a change.
	callerRole CallerRole
}

type preparedCommandRequest struct {
	request   SubmitServiceCommandRequest
	arguments any
	digest    [sha256.Size]byte
}

// SubmitServiceCommand admits work only against the exact ready publication
// observed under the process-host lock. Idempotent replay is checked first so
// an already committed request remains readable after availability changes.
func (host *Host) SubmitServiceCommand(
	ctx context.Context,
	actor session.Session,
	serviceID string,
	request SubmitServiceCommandRequest,
) (SubmitServiceCommandResult, error) {
	prepared, err := prepareServiceCommandRequest(serviceID, request)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	role, replay, found, err := host.repository.findServiceCommandReplay(ctx, actor, prepared)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	} else if found {
		return SubmitServiceCommandResult{Command: replay, Replayed: true}, nil
	}

	host.mu.Lock()
	defer host.mu.Unlock()
	if host.draining {
		return SubmitServiceCommandResult{}, ErrProcessHostDraining
	}
	process, operation, err := host.commandOperationLocked(role, serviceID, prepared.request)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	_, argumentValidator, err := compileSchema(operation.InputSchema)
	if err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("%w: compile captured input schema: %v", ErrServiceCommandInvalid, err)
	}
	if err := argumentValidator.Validate(prepared.arguments); err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("%w: arguments do not match operation schema: %v", ErrServiceCommandInvalid, err)
	}
	resultSchema, _, err := compileSchema(operation.ResultSchema)
	if err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("%w: compile captured result schema: %v", ErrServiceCommandInvalid, err)
	}
	return host.repository.createServiceCommand(ctx, actor, prepared, commandContract{
		serviceID: serviceID, serviceSessionID: process.sessionID,
		operation: operation, resultSchema: resultSchema, callerRole: role,
	})
}

func (host *Host) commandOperationLocked(
	role CallerRole,
	serviceID string,
	request SubmitServiceCommandRequest,
) (*ownedProcess, Operation, error) {
	var process *ownedProcess
	for _, candidate := range host.processes {
		if candidate.serviceID == serviceID {
			process = candidate
			break
		}
	}
	if process == nil || process.state != RuntimeStarting && process.state != RuntimeRunning || process.publication == nil {
		return nil, Operation{}, ErrServiceCommandUnavailable
	}
	publication := process.publication
	if !publication.Ready || !host.now().UTC().Before(publication.FreshUntil) {
		return nil, Operation{}, ErrServiceCommandUnavailable
	}
	if role == "" {
		return nil, Operation{}, ErrServiceCommandForbidden
	}
	for _, operation := range publication.Operations {
		if operation.ID != request.OperationID || operation.Version != request.OperationVersion {
			continue
		}
		for _, allowed := range operation.AllowedCallers {
			if role.permittedBy(allowed) {
				return process, operation, nil
			}
		}
		return nil, Operation{}, ErrServiceCommandForbidden
	}
	return nil, Operation{}, ErrServiceCommandUnavailable
}

func prepareServiceCommandRequest(serviceID string, request SubmitServiceCommandRequest) (preparedCommandRequest, error) {
	if err := identity.Validate(serviceID, "svc"); err != nil {
		return preparedCommandRequest{}, fmt.Errorf("%w: service ID: %v", ErrServiceCommandInvalid, err)
	}
	if err := validateIdentifier(request.OperationID, MaxOperationIDBytes); err != nil || request.OperationVersion < 1 {
		return preparedCommandRequest{}, fmt.Errorf("%w: invalid operation identity", ErrServiceCommandInvalid)
	}
	if err := validateIdempotencyKey(request.IdempotencyKey); err != nil {
		return preparedCommandRequest{}, err
	}
	if err := validateOptionalText(request.CorrelationID, MaxServiceCommandCorrelationBytes); err != nil {
		return preparedCommandRequest{}, fmt.Errorf("%w: correlation_id: %v", ErrServiceCommandInvalid, err)
	}
	canonical, value, err := canonicalCommandObject(request.Arguments, MaxServiceCommandRequestBytes)
	if err != nil {
		return preparedCommandRequest{}, fmt.Errorf("%w: arguments: %v", ErrServiceCommandInvalid, err)
	}
	request.Arguments = canonical
	digestDocument := struct {
		ServiceID        string          `json:"service_id"`
		OperationID      string          `json:"operation_id"`
		OperationVersion int             `json:"operation_version"`
		Arguments        json.RawMessage `json:"arguments"`
		CorrelationID    string          `json:"correlation_id,omitempty"`
	}{serviceID, request.OperationID, request.OperationVersion, canonical, request.CorrelationID}
	digestJSON, err := json.Marshal(digestDocument)
	if err != nil {
		return preparedCommandRequest{}, err
	}
	return preparedCommandRequest{request: request, arguments: value, digest: sha256.Sum256(digestJSON)}, nil
}

func validateIdempotencyKey(value string) error {
	if value == "" || len(value) > 128 {
		return fmt.Errorf("%w: idempotency_key must contain 1 to 128 bytes", ErrServiceCommandInvalid)
	}
	for _, character := range value {
		if !(character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' ||
			character >= '0' && character <= '9' || strings.ContainsRune("._~-", character)) {
			return fmt.Errorf("%w: idempotency_key contains an unsupported character", ErrServiceCommandInvalid)
		}
	}
	return nil
}

func validateOptionalText(value string, maximum int) error {
	if value == "" {
		return nil
	}
	if len(value) > maximum || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return fmt.Errorf("must be trimmed UTF-8 of at most %d bytes", maximum)
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

func canonicalCommandObject(input json.RawMessage, maximum int) (json.RawMessage, any, error) {
	canonical, err := canonicalJSONObject(input, maximum)
	if err != nil {
		return nil, nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(canonical))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("contains trailing JSON")
	}
	return canonical, value, nil
}

func callerRoleFromSession(role session.Role) CallerRole {
	switch role {
	case session.RoleOperator:
		return CallerOperator
	case session.RoleAgent:
		return CallerAgent
	default:
		return ""
	}
}

// findServiceCommandReplay authorizes the caller, resolving its role, and
// returns an exact idempotent replay when there is one. The resolved role is
// what the operation is matched against.
func (repository *ProjectRepository) findServiceCommandReplay(
	ctx context.Context,
	actor session.Session,
	prepared preparedCommandRequest,
) (CallerRole, ServiceCommand, bool, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	role, _, scope, err := repository.authorizeServiceCommandCaller(ctx, repository.store.DB(), actor, repository.now().UTC())
	if err != nil {
		return "", ServiceCommand{}, false, err
	}
	command, digest, err := readServiceCommandByIdempotency(ctx, repository.store.DB(), scope, prepared.request.IdempotencyKey)
	if errors.Is(err, sql.ErrNoRows) {
		return role, ServiceCommand{}, false, nil
	}
	if err != nil {
		return "", ServiceCommand{}, false, err
	}
	if !bytes.Equal(digest, prepared.digest[:]) {
		return "", ServiceCommand{}, false, ErrServiceCommandIdempotencyConflict
	}
	return role, command, true, nil
}

func (repository *ProjectRepository) createServiceCommand(
	ctx context.Context,
	actor session.Session,
	prepared preparedCommandRequest,
	contract commandContract,
) (SubmitServiceCommandResult, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return SubmitServiceCommandResult{}, ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	role, memberID, scope, err := repository.authorizeServiceCommandCaller(ctx, tx, actor, now)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	if replay, digest, err := readServiceCommandByIdempotency(ctx, tx, scope, prepared.request.IdempotencyKey); err == nil {
		if !bytes.Equal(digest, prepared.digest[:]) {
			return SubmitServiceCommandResult{}, ErrServiceCommandIdempotencyConflict
		}
		return SubmitServiceCommandResult{Command: replay, Replayed: true}, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return SubmitServiceCommandResult{}, err
	}
	// The operation was matched for the role resolved before this transaction.
	// A profile that changed in between is refused, never recorded as the
	// other role.
	if role != contract.callerRole {
		return SubmitServiceCommandResult{}, ErrServiceCommandForbidden
	}
	var currentSessionID string
	err = tx.QueryRowContext(ctx, `SELECT c.session_id
FROM plugin_service_current_sessions c
JOIN plugin_service_sessions s ON s.session_id = c.session_id AND s.service_id = c.service_id
JOIN plugin_enablements e ON e.service_id = c.service_id
WHERE c.service_id = ? AND c.session_id = ? AND s.status = 'active'
	  AND s.expires_at_us > ? AND s.server_instance_id = ?
	  AND e.enabled = 1 AND e.revision = s.enablement_revision`,
		contract.serviceID, contract.serviceSessionID, now.UnixMicro(), repository.serverInstanceID).Scan(&currentSessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return SubmitServiceCommandResult{}, ErrServiceCommandUnavailable
	}
	if err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("verify service command fence: %w", err)
	}
	if err := enforceServiceCommandLimit(ctx, tx, `SELECT count(*) FROM plugin_service_commands
WHERE service_id = ? AND state = 'accepted'`, DefaultAcceptedCommandsPerService, "accepted commands for service", contract.serviceID); err != nil {
		return SubmitServiceCommandResult{}, err
	}
	if err := enforceServiceCommandLimit(ctx, tx, `SELECT count(*) FROM plugin_service_commands
WHERE state IN ('accepted', 'dispatched', 'cancelling')`, DefaultOutstandingCommandsPerProject, "outstanding commands for project"); err != nil {
		return SubmitServiceCommandResult{}, err
	}
	commandID, err := identity.GenerateFrom("cmd", repository.entropy)
	if err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("generate service command ID: %w", err)
	}
	var storedMemberID any
	if memberID != "" {
		storedMemberID = memberID
	}
	var correlation any
	if prepared.request.CorrelationID != "" {
		correlation = prepared.request.CorrelationID
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO plugin_service_commands(
command_id, service_id, service_session_id, operation_id, operation_version,
operation_destructive, arguments_json, result_schema_json, requester_role,
requester_member_id, requester_scope, idempotency_key, request_digest_sha256,
correlation_id, state, created_at_us, updated_at_us
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'accepted', ?, ?)`,
		commandID, contract.serviceID, contract.serviceSessionID,
		contract.operation.ID, contract.operation.Version, contract.operation.Destructive,
		string(prepared.request.Arguments), string(contract.resultSchema), role,
		storedMemberID, scope, prepared.request.IdempotencyKey, prepared.digest[:], correlation,
		now.UnixMicro(), now.UnixMicro())
	if err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("insert service command: %w", err)
	}
	command, _, err := readServiceCommandByIdempotency(ctx, tx, scope, prepared.request.IdempotencyKey)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	acceptedSequence, err := repository.appendServiceCommandEvent(ctx, tx, actorEvent(role, memberID), command, "service.command.accepted", now)
	if err != nil {
		return SubmitServiceCommandResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_commands SET accepted_event_sequence=? WHERE command_id=?`, acceptedSequence, command.ID); err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("store accepted event sequence: %w", err)
	}
	command.AcceptedSequence = acceptedSequence
	if err := repository.appendServiceCommandActivity(ctx, tx, actorEvent(role, memberID), command, "service.command.invoke", now); err != nil {
		return SubmitServiceCommandResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SubmitServiceCommandResult{}, fmt.Errorf("commit service command: %w", err)
	}
	repository.notifyCommandEventCommitted()
	return SubmitServiceCommandResult{Command: command}, nil
}

func enforceServiceCommandLimit(ctx context.Context, tx *sql.Tx, query string, limit int, name string, args ...any) error {
	var count int
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return fmt.Errorf("count %s: %w", name, err)
	}
	if count >= limit {
		return fmt.Errorf("%w: maximum %s is %d", ErrServiceCommandResourceLimit, name, limit)
	}
	return nil
}

func (repository *ProjectRepository) authorizeServiceCommandCaller(
	ctx context.Context,
	querier projectEnablementQuerier,
	actor session.Session,
	now time.Time,
) (CallerRole, string, string, error) {
	role := callerRoleFromSession(actor.Role)
	if actor.ID == "" || actor.ServerInstanceID != repository.serverInstanceID ||
		actor.Status != session.StatusActive || role == "" {
		return "", "", "", ErrServiceCommandForbidden
	}
	var storedRole, status string
	var storedMemberID sql.NullString
	err := querier.QueryRowContext(ctx, `SELECT role, acting_member_id, status
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.ID, repository.serverInstanceID, now.UnixMicro()).Scan(&storedRole, &storedMemberID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrServiceCommandForbidden
	}
	if err != nil {
		return "", "", "", fmt.Errorf("authorize service command caller: %w", err)
	}
	memberID := ""
	if storedMemberID.Valid {
		memberID = storedMemberID.String
	}
	if storedRole != string(actor.Role) || status != string(session.StatusActive) || memberID != actor.ActingMemberID {
		return "", "", "", ErrServiceCommandForbidden
	}
	if role == CallerOperator {
		return role, memberID, "operator", nil
	}
	var memberStatus, currentSessionID string
	err = querier.QueryRowContext(ctx, `SELECT m.status, a.current_session_id
FROM members m JOIN agent_members a ON a.member_id = m.member_id
WHERE m.member_id = ?`, memberID).Scan(&memberStatus, &currentSessionID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (memberStatus != "active" || currentSessionID != actor.ID) {
		return "", "", "", ErrServiceCommandForbidden
	}
	if err != nil {
		return "", "", "", fmt.Errorf("authorize service command agent: %w", err)
	}
	// Only an authorized agent session reaches here: a stale session or a
	// dismissed member was forbidden above and is never resolved to a role.
	// The member's active profile then decides between agent and coordinator.
	var profile string
	if err := querier.QueryRowContext(ctx, `SELECT profile FROM agent_members WHERE member_id = ?`, memberID).Scan(&profile); err != nil {
		return "", "", "", fmt.Errorf("resolve service command caller profile: %w", err)
	}
	switch profile {
	case "worker":
	case "coordinator":
		role = CallerCoordinator
	default:
		return "", "", "", ErrServiceCommandForbidden
	}
	return role, memberID, "member:" + memberID, nil
}

type commandEventActor struct {
	role     string
	memberID string
}

// actorEvent names the caller of a durable event or activity. Those records
// keep their session roles: a coordinator is recorded as the agent it is.
func actorEvent(role CallerRole, memberID string) commandEventActor {
	if role == CallerCoordinator {
		role = CallerAgent
	}
	return commandEventActor{role: string(role), memberID: memberID}
}

func systemCommandEvent() commandEventActor { return commandEventActor{role: "system"} }

func (repository *ProjectRepository) appendServiceCommandEvent(
	ctx context.Context,
	tx *sql.Tx,
	actor commandEventActor,
	command ServiceCommand,
	eventType string,
	now time.Time,
) (int64, error) {
	eventID, err := identity.GenerateFrom("evt", repository.entropy)
	if err != nil {
		return 0, fmt.Errorf("generate service command event ID: %w", err)
	}
	payload, err := json.Marshal(struct {
		ServiceID        string              `json:"service_id"`
		OperationID      string              `json:"operation_id"`
		OperationVersion int                 `json:"operation_version"`
		State            ServiceCommandState `json:"state"`
	}{command.ServiceID, command.OperationID, command.OperationVersion, command.State})
	if err != nil {
		return 0, err
	}
	var memberID any
	if actor.memberID != "" {
		memberID = actor.memberID
	}
	var correlation any
	if command.CorrelationID != "" {
		correlation = command.CorrelationID
	}
	sequence, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(
sequence, event_id, event_type, schema_version, committed_at_us, actor_role,
actor_member_id, affected_entity_type, affected_entity_id, affected_revision,
operation, idempotency_key, correlation_id, target_service_id, payload_json
) VALUES(?, ?, ?, 1, ?, ?, ?, 'service_command', ?, ?, ?, ?, ?, ?, ?)`,
		sequence, eventID, eventType, now.UnixMicro(), actor.role, memberID, command.ID, command.Revision,
		command.OperationID, command.IdempotencyKey, correlation, command.ServiceID, string(payload))
	if err != nil {
		return 0, fmt.Errorf("append %s event: %w", eventType, err)
	}
	return sequence, nil
}

func (repository *ProjectRepository) appendServiceCommandActivity(
	ctx context.Context,
	tx *sql.Tx,
	actor commandEventActor,
	command ServiceCommand,
	action string,
	now time.Time,
) error {
	activityID, err := identity.GenerateFrom("act", repository.entropy)
	if err != nil {
		return err
	}
	var memberID any
	if actor.memberID != "" {
		memberID = actor.memberID
	}
	var correlation any
	if command.CorrelationID != "" {
		correlation = command.CorrelationID
	}
	summary, err := json.Marshal(struct {
		ServiceID   string              `json:"service_id"`
		OperationID string              `json:"operation_id"`
		State       ServiceCommandState `json:"state"`
	}{command.ServiceID, command.OperationID, command.State})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO activity_records(
activity_id, occurred_at_us, actor_role, actor_member_id, action,
target_type, target_id, outcome, correlation_id, summary_json
) VALUES(?, ?, ?, ?, ?, 'service_command', ?, 'succeeded', ?, ?)`,
		activityID, now.UnixMicro(), actor.role, memberID, action, command.ID, correlation, string(summary))
	if err != nil {
		return fmt.Errorf("append %s activity: %w", action, err)
	}
	return nil
}

func (repository *ProjectRepository) notifyCommandEventCommitted() {
	if repository.onDurableEventCommitted != nil {
		repository.onDurableEventCommitted()
	}
}

func (repository *ProjectRepository) ClaimServiceCommand(
	ctx context.Context,
	credential session.Credential,
) (*ServiceCommand, error) {
	authenticated, err := repository.AuthenticateService(ctx, credential)
	if err != nil {
		return nil, err
	}
	// A dispatched command is a durable hold.
	releaseHold, err := repository.reserveHold(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHold()
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return nil, ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, authenticated, now); err != nil {
		return nil, err
	}
	var commandID string
	err = tx.QueryRowContext(ctx, `SELECT command_id FROM plugin_service_commands
WHERE service_id = ? AND service_session_id = ? AND state = 'accepted'
ORDER BY creation_sequence LIMIT 1`, authenticated.ServiceID, authenticated.Session.ID).Scan(&commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("select service command claim: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE plugin_service_commands SET
state = 'dispatched', revision = revision + 1,
updated_at_us = max(?, updated_at_us), dispatched_at_us = max(?, updated_at_us)
WHERE command_id = ? AND state = 'accepted'`, now.UnixMicro(), now.UnixMicro(), commandID)
	if err != nil {
		return nil, fmt.Errorf("claim service command: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return nil, ErrServiceCommandStateConflict
	}
	command, _, err := readServiceCommandByID(ctx, tx, commandID)
	if err != nil {
		return nil, err
	}
	if _, err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), command, "service.command.dispatched", command.UpdatedAt); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit service command claim: %w", err)
	}
	repository.notifyCommandEventCommitted()
	return &command, nil
}

func verifyCurrentServiceSession(
	ctx context.Context,
	querier projectEnablementQuerier,
	serverInstanceID string,
	authenticated ServiceSession,
	now time.Time,
) error {
	var one int
	err := querier.QueryRowContext(ctx, `SELECT 1
FROM plugin_service_current_sessions c
JOIN plugin_service_sessions s ON s.session_id = c.session_id AND s.service_id = c.service_id
JOIN plugin_enablements e ON e.service_id = c.service_id
WHERE c.service_id = ? AND c.session_id = ? AND s.status = 'active'
	  AND s.expires_at_us > ? AND s.server_instance_id = ?
	  AND e.enabled = 1 AND e.revision = s.enablement_revision`,
		authenticated.ServiceID, authenticated.Session.ID, now.UnixMicro(), serverInstanceID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrServiceSessionFence
	}
	if err != nil {
		return fmt.Errorf("verify current service session: %w", err)
	}
	return nil
}

func (repository *ProjectRepository) CancelServiceCommand(
	ctx context.Context,
	actor session.Session,
	commandID string,
) (ServiceCommand, error) {
	if err := identity.Validate(commandID, "cmd"); err != nil {
		return ServiceCommand{}, fmt.Errorf("%w: command ID: %v", ErrServiceCommandInvalid, err)
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return ServiceCommand{}, ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return ServiceCommand{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	role, memberID, scope, err := repository.authorizeServiceCommandCaller(ctx, tx, actor, now)
	if err != nil {
		return ServiceCommand{}, err
	}
	command, _, err := readServiceCommandByID(ctx, tx, commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceCommand{}, ErrServiceCommandNotFound
	}
	if err != nil {
		return ServiceCommand{}, err
	}
	if role != CallerOperator && scope != "member:"+command.RequesterMemberID {
		return ServiceCommand{}, ErrServiceCommandForbidden
	}
	if command.State == ServiceCommandCancelled {
		return command, nil
	}
	if command.State != ServiceCommandAccepted {
		return ServiceCommand{}, ErrServiceCommandStateConflict
	}
	_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET
state = 'cancelled', revision = revision + 1,
updated_at_us = max(?, updated_at_us), terminal_at_us = max(?, updated_at_us),
terminal_code = 'cancelled_by_request', terminal_summary = 'cancelled before dispatch'
WHERE command_id = ? AND state = 'accepted'`, now.UnixMicro(), now.UnixMicro(), commandID)
	if err != nil {
		return ServiceCommand{}, err
	}
	command, _, err = readServiceCommandByID(ctx, tx, commandID)
	if err != nil {
		return ServiceCommand{}, err
	}
	actorInfo := actorEvent(role, memberID)
	if _, err := repository.appendServiceCommandEvent(ctx, tx, actorInfo, command, "service.command.cancelled", command.UpdatedAt); err != nil {
		return ServiceCommand{}, err
	}
	if err := repository.appendServiceCommandActivity(ctx, tx, actorInfo, command, "service.command.resolve", command.UpdatedAt); err != nil {
		return ServiceCommand{}, err
	}
	if err := tx.Commit(); err != nil {
		return ServiceCommand{}, err
	}
	repository.notifyCommandEventCommitted()
	return command, nil
}

func (repository *ProjectRepository) ReportServiceCommandResult(
	ctx context.Context,
	credential session.Credential,
	commandID string,
	request ReportServiceCommandRequest,
) (ServiceCommand, error) {
	if err := identity.Validate(commandID, "cmd"); err != nil {
		return ServiceCommand{}, fmt.Errorf("%w: command ID: %v", ErrServiceCommandInvalid, err)
	}
	preparedResult, err := prepareServiceCommandResult(request)
	if err != nil {
		return ServiceCommand{}, err
	}
	authenticated, _, err := repository.authenticateService(ctx, credential, true, false)
	if err != nil {
		return ServiceCommand{}, err
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return ServiceCommand{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, authenticated, now); err != nil {
		return ServiceCommand{}, err
	}
	command, resultSchema, err := readServiceCommandByID(ctx, tx, commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceCommand{}, ErrServiceCommandNotFound
	}
	if err != nil {
		return ServiceCommand{}, err
	}
	if command.ServiceID != authenticated.ServiceID {
		return ServiceCommand{}, ErrServiceCommandForbidden
	}
	if terminalReportMatches(command, request, preparedResult) {
		return command, nil
	}
	if command.EffectCutoffReason != "" {
		return ServiceCommand{}, ErrServiceCommandStateConflict
	}
	if command.State != ServiceCommandDispatched && command.State != ServiceCommandOutcomeUnknown {
		return ServiceCommand{}, ErrServiceCommandStateConflict
	}
	if command.State == ServiceCommandOutcomeUnknown && request.Outcome == ServiceCommandOutcomeUnknown {
		return ServiceCommand{}, ErrServiceCommandStateConflict
	}
	if command.State == ServiceCommandDispatched && command.ServiceSessionID != authenticated.Session.ID {
		return ServiceCommand{}, ErrServiceCommandStateConflict
	}
	if request.Outcome == ServiceCommandSucceeded {
		_, validator, compileErr := compileSchema(resultSchema)
		if compileErr != nil {
			return ServiceCommand{}, fmt.Errorf("compile captured result schema: %w", compileErr)
		}
		if err := validator.Validate(preparedResult.value); err != nil {
			return ServiceCommand{}, fmt.Errorf("%w: result does not match captured schema: %v", ErrServiceCommandInvalid, err)
		}
	}
	code, summary := "succeeded", "service reported success"
	var resultJSON any = string(preparedResult.canonical)
	var reportingSession any = authenticated.Session.ID
	if request.Outcome != ServiceCommandSucceeded {
		code, summary, resultJSON = request.FailureCode, request.FailureSummary, nil
	}
	if request.Outcome == ServiceCommandOutcomeUnknown {
		// The schema deliberately uses NULL for both core-imposed and
		// service-reported uncertainty. The immutable dispatch session still
		// identifies who owned the command at the uncertain boundary.
		reportingSession = nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE plugin_service_commands SET
state = ?, revision = revision + 1,
updated_at_us = max(?, updated_at_us, dispatched_at_us),
terminal_at_us = max(?, updated_at_us, dispatched_at_us),
terminal_code = ?, terminal_summary = ?, result_json = ?, reporting_session_id = ?
WHERE command_id = ? AND state = ?`, request.Outcome, now.UnixMicro(), now.UnixMicro(),
		code, summary, resultJSON, reportingSession, commandID, command.State)
	if err != nil {
		return ServiceCommand{}, fmt.Errorf("report service command result: %w", err)
	}
	command, _, err = readServiceCommandByID(ctx, tx, commandID)
	if err != nil {
		return ServiceCommand{}, err
	}
	eventType := "service.command." + string(command.State)
	if _, err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), command, eventType, command.UpdatedAt); err != nil {
		return ServiceCommand{}, err
	}
	if err := repository.appendServiceCommandActivity(ctx, tx, systemCommandEvent(), command, "service.command.resolve", command.UpdatedAt); err != nil {
		return ServiceCommand{}, err
	}
	if err := tx.Commit(); err != nil {
		return ServiceCommand{}, fmt.Errorf("commit service command result: %w", err)
	}
	repository.notifyCommandEventCommitted()
	return command, nil
}

// resolveCommandsForLostServiceSessionTx is part of the service-session fence
// transaction. Work that was never returned to the service is cancelled;
// work already returned is uncertain and is never dispatched again.
func (repository *ProjectRepository) resolveCommandsForLostServiceSessionTx(
	ctx context.Context,
	tx *sql.Tx,
	serviceSessionID string,
	now time.Time,
) error {
	rows, err := tx.QueryContext(ctx, serviceCommandSelect+`
WHERE service_session_id = ? AND state IN ('accepted', 'dispatched', 'cancelling')
ORDER BY creation_sequence`, serviceSessionID)
	if err != nil {
		return fmt.Errorf("list commands for lost service session: %w", err)
	}
	type pending struct {
		command ServiceCommand
		state   ServiceCommandState
	}
	commands := []pending{}
	for rows.Next() {
		command, _, err := scanServiceCommand(rows)
		if err != nil {
			rows.Close()
			return err
		}
		commands = append(commands, pending{command: command, state: command.State})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range commands {
		state := ServiceCommandCancelled
		code := "service_session_lost"
		summary := "service session ended before dispatch"
		if item.state == ServiceCommandDispatched || item.state == ServiceCommandCancelling {
			state = ServiceCommandOutcomeUnknown
			summary = "service session ended after dispatch"
		}
		result, err := tx.ExecContext(ctx, `UPDATE plugin_service_commands SET
state = ?, revision = revision + 1,
updated_at_us = max(?, updated_at_us, coalesce(dispatched_at_us, 0)),
terminal_at_us = max(?, updated_at_us, coalesce(dispatched_at_us, 0)),
terminal_code = ?, terminal_summary = ?
WHERE command_id = ? AND state = ?`, state, now.UnixMicro(), now.UnixMicro(),
			code, summary, item.command.ID, item.state)
		if err != nil {
			return fmt.Errorf("resolve command for lost service session: %w", err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return ErrServiceCommandStateConflict
		}
		command, _, err := readServiceCommandByID(ctx, tx, item.command.ID)
		if err != nil {
			return err
		}
		eventType := "service.command." + string(state)
		if _, err := repository.appendServiceCommandEvent(ctx, tx, systemCommandEvent(), command, eventType, command.UpdatedAt); err != nil {
			return err
		}
		if err := repository.appendServiceCommandActivity(ctx, tx, systemCommandEvent(), command, "service.command.resolve", command.UpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

type preparedCommandResult struct {
	canonical json.RawMessage
	value     any
}

func prepareServiceCommandResult(request ReportServiceCommandRequest) (preparedCommandResult, error) {
	switch request.Outcome {
	case ServiceCommandSucceeded:
		if request.FailureCode != "" || request.FailureSummary != "" {
			return preparedCommandResult{}, fmt.Errorf("%w: success cannot carry failure fields", ErrServiceCommandInvalid)
		}
		canonical, value, err := canonicalCommandObject(request.Result, MaxServiceCommandJSONBytes)
		if err != nil {
			return preparedCommandResult{}, fmt.Errorf("%w: result: %v", ErrServiceCommandInvalid, err)
		}
		return preparedCommandResult{canonical: canonical, value: value}, nil
	case ServiceCommandFailed, ServiceCommandOutcomeUnknown:
		if len(request.Result) != 0 {
			return preparedCommandResult{}, fmt.Errorf("%w: non-success cannot carry a result", ErrServiceCommandInvalid)
		}
		if err := validateTerminalCode(request.FailureCode); err != nil {
			return preparedCommandResult{}, err
		}
		if err := validateRequiredText(request.FailureSummary, MaxServiceCommandTerminalSummary); err != nil {
			return preparedCommandResult{}, fmt.Errorf("%w: failure_summary: %v", ErrServiceCommandInvalid, err)
		}
		return preparedCommandResult{}, nil
	case ServiceCommandCancelled:
		if len(request.Result) != 0 || request.FailureCode != "" || request.FailureSummary != "" {
			return preparedCommandResult{}, fmt.Errorf("%w: cancellation proof cannot carry result or failure fields", ErrServiceCommandInvalid)
		}
		return preparedCommandResult{}, nil
	default:
		return preparedCommandResult{}, fmt.Errorf("%w: invalid outcome", ErrServiceCommandInvalid)
	}
}

func validateTerminalCode(value string) error {
	if err := validateIdentifier(value, MaxServiceCommandTerminalCodeBytes); err != nil {
		return fmt.Errorf("%w: failure_code: %v", ErrServiceCommandInvalid, err)
	}
	return nil
}

func validateRequiredText(value string, maximum int) error {
	if value == "" {
		return errors.New("value is required")
	}
	return validateOptionalText(value, maximum)
}

func terminalReportMatches(command ServiceCommand, request ReportServiceCommandRequest, prepared preparedCommandResult) bool {
	if command.State != request.Outcome {
		return false
	}
	if request.Outcome == ServiceCommandSucceeded {
		return bytes.Equal(command.Result, prepared.canonical)
	}
	return command.TerminalCode == request.FailureCode && command.TerminalSummary == request.FailureSummary
}

func (repository *ProjectRepository) GetServiceCommand(
	ctx context.Context,
	actor session.Session,
	commandID string,
) (ServiceCommand, error) {
	if err := identity.Validate(commandID, "cmd"); err != nil {
		return ServiceCommand{}, fmt.Errorf("%w: command ID: %v", ErrServiceCommandInvalid, err)
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	role, _, scope, err := repository.authorizeServiceCommandCaller(ctx, repository.store.DB(), actor, repository.now().UTC())
	if err != nil {
		return ServiceCommand{}, err
	}
	command, _, err := readServiceCommandByID(ctx, repository.store.DB(), commandID)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceCommand{}, ErrServiceCommandNotFound
	}
	if err == nil && role.actsAsAgent() && command.RequesterMemberID != strings.TrimPrefix(scope, "member:") {
		return ServiceCommand{}, ErrServiceCommandNotFound
	}
	return command, err
}

func (repository *ProjectRepository) ListServiceCommands(
	ctx context.Context,
	actor session.Session,
	afterSequence int64,
	limit int,
) (ServiceCommandPage, error) {
	return repository.ListServiceCommandsOrdered(ctx, actor, ServiceCommandListOptions{AfterSequence: afterSequence, Limit: limit})
}

func (repository *ProjectRepository) ListServiceCommandsOrdered(ctx context.Context, actor session.Session, options ServiceCommandListOptions) (ServiceCommandPage, error) {
	afterSequence, limit := options.AfterSequence, options.Limit
	if afterSequence < 0 {
		return ServiceCommandPage{}, fmt.Errorf("%w: cursor cannot be negative", ErrServiceCommandInvalid)
	}
	if limit == 0 {
		limit = defaultServiceCommandListLimit
	}
	maxLimit := maxServiceCommandListLimit
	if options.Desc {
		maxLimit = 200
	}
	if limit < 1 || limit > maxLimit {
		return ServiceCommandPage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrServiceCommandInvalid, maxLimit)
	}
	if options.BeforeSequence < 0 || (options.Desc && afterSequence != 0) || (!options.Desc && options.BeforeSequence != 0) {
		return ServiceCommandPage{}, fmt.Errorf("%w: invalid cursor", ErrServiceCommandInvalid)
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	role, _, scope, err := repository.authorizeServiceCommandCaller(ctx, repository.store.DB(), actor, repository.now().UTC())
	if err != nil {
		return ServiceCommandPage{}, err
	}
	var watermark int64
	watermarkQuery := "SELECT coalesce(max(creation_sequence), 0) FROM plugin_service_commands"
	var visibilityArgs []any
	if role.actsAsAgent() {
		watermarkQuery += " WHERE requester_scope = ?"
		visibilityArgs = append(visibilityArgs, scope)
	}
	if err := repository.store.DB().QueryRowContext(ctx, watermarkQuery, visibilityArgs...).Scan(&watermark); err != nil {
		return ServiceCommandPage{}, err
	}
	if afterSequence > watermark {
		return ServiceCommandPage{}, fmt.Errorf("%w: cursor exceeds watermark", ErrServiceCommandInvalid)
	}
	page := ServiceCommandPage{Commands: []ServiceCommand{}, ThroughSequence: afterSequence}
	if options.Desc {
		before := options.BeforeSequence
		if before == 0 || before > watermark+1 {
			before = watermark + 1
		}
		query := serviceCommandSelect + "WHERE creation_sequence < ?"
		args := []any{before}
		if role.actsAsAgent() {
			query += " AND requester_scope = ?"
			args = append(args, scope)
		}
		query += " ORDER BY creation_sequence DESC LIMIT ?"
		args = append(args, limit+1)
		rows, queryErr := repository.store.DB().QueryContext(ctx, query, args...)
		if queryErr != nil {
			return ServiceCommandPage{}, queryErr
		}
		defer rows.Close()
		for rows.Next() {
			command, _, scanErr := scanServiceCommand(rows)
			if scanErr != nil {
				return ServiceCommandPage{}, scanErr
			}
			page.Commands = append(page.Commands, command)
		}
		if err := rows.Err(); err != nil {
			return ServiceCommandPage{}, err
		}
		if len(page.Commands) > limit {
			page.HasMore = true
			page.Commands = page.Commands[:limit]
		}
		if len(page.Commands) > 0 {
			newest := page.Commands[0].CreationSequence
			page.ThroughSequence = newest
			if page.HasMore {
				next := page.Commands[len(page.Commands)-1].CreationSequence
				page.NextBeforeCreationSequence = &next
			}
		}
		return page, nil
	}
	query := serviceCommandSelect + "WHERE creation_sequence > ? AND creation_sequence <= ?"
	args := []any{afterSequence, watermark}
	if role.actsAsAgent() {
		query += " AND requester_scope = ?"
		args = append(args, scope)
	}
	query += " ORDER BY creation_sequence LIMIT ?"
	args = append(args, limit)
	rows, err := repository.store.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return ServiceCommandPage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		command, _, err := scanServiceCommand(rows)
		if err != nil {
			return ServiceCommandPage{}, err
		}
		page.Commands = append(page.Commands, command)
		page.ThroughSequence = command.CreationSequence
	}
	if err := rows.Err(); err != nil {
		return ServiceCommandPage{}, err
	}
	page.HasMore = page.ThroughSequence < watermark
	return page, nil
}

const serviceCommandSelect = `SELECT creation_sequence, coalesce(accepted_event_sequence,0), command_id, service_id,
service_session_id, operation_id, operation_version, operation_destructive,
arguments_json, result_schema_json, requester_role, requester_member_id,
idempotency_key, request_digest_sha256, correlation_id, state, revision,
created_at_us, updated_at_us, dispatched_at_us, terminal_at_us,
terminal_code, terminal_summary, result_json, request_outcome, effect_epoch, effect_cutoff_reason
FROM plugin_service_commands `

type commandScanner interface{ Scan(...any) error }

func readServiceCommandByID(ctx context.Context, querier projectEnablementQuerier, commandID string) (ServiceCommand, json.RawMessage, error) {
	return scanServiceCommand(querier.QueryRowContext(ctx, serviceCommandSelect+"WHERE command_id = ?", commandID))
}

func readServiceCommandByIdempotency(
	ctx context.Context,
	querier projectEnablementQuerier,
	scope, key string,
) (ServiceCommand, []byte, error) {
	command, _, err := scanServiceCommand(querier.QueryRowContext(ctx, serviceCommandSelect+"WHERE requester_scope = ? AND idempotency_key = ?", scope, key))
	if err != nil {
		return ServiceCommand{}, nil, err
	}
	var digest []byte
	if err := querier.QueryRowContext(ctx, `SELECT request_digest_sha256 FROM plugin_service_commands
WHERE requester_scope = ? AND idempotency_key = ?`, scope, key).Scan(&digest); err != nil {
		return ServiceCommand{}, nil, err
	}
	return command, digest, nil
}

func scanServiceCommand(scanner commandScanner) (ServiceCommand, json.RawMessage, error) {
	var command ServiceCommand
	var destructive int
	var arguments, resultSchema string
	var requesterMemberID, correlationID, terminalCode, terminalSummary, resultJSON sql.NullString
	var requestOutcome, cutoffReason sql.NullString
	var digest []byte
	var createdAtUS, updatedAtUS int64
	var dispatchedAtUS, terminalAtUS sql.NullInt64
	err := scanner.Scan(&command.CreationSequence, &command.AcceptedSequence, &command.ID, &command.ServiceID,
		&command.ServiceSessionID, &command.OperationID, &command.OperationVersion, &destructive,
		&arguments, &resultSchema, &command.RequesterRole, &requesterMemberID,
		&command.IdempotencyKey, &digest, &correlationID, &command.State, &command.Revision,
		&createdAtUS, &updatedAtUS, &dispatchedAtUS, &terminalAtUS,
		&terminalCode, &terminalSummary, &resultJSON, &requestOutcome, &command.EffectEpoch, &cutoffReason)
	if err != nil {
		return ServiceCommand{}, nil, err
	}
	command.Destructive = destructive == 1
	if requestOutcome.Valid {
		value := ServiceCommandState(requestOutcome.String)
		command.RequestOutcome = &value
	}
	command.EffectCutoffReason = cutoffReason.String
	command.Arguments = json.RawMessage(arguments)
	command.CreatedAt = time.UnixMicro(createdAtUS).UTC()
	command.UpdatedAt = time.UnixMicro(updatedAtUS).UTC()
	if requesterMemberID.Valid {
		command.RequesterMemberID = requesterMemberID.String
	}
	if correlationID.Valid {
		command.CorrelationID = correlationID.String
	}
	if dispatchedAtUS.Valid {
		value := time.UnixMicro(dispatchedAtUS.Int64).UTC()
		command.DispatchedAt = &value
	}
	if terminalAtUS.Valid {
		value := time.UnixMicro(terminalAtUS.Int64).UTC()
		command.TerminalAt = &value
	}
	if terminalCode.Valid {
		command.TerminalCode = terminalCode.String
	}
	if terminalSummary.Valid {
		command.TerminalSummary = terminalSummary.String
	}
	if resultJSON.Valid {
		command.Result = json.RawMessage(resultJSON.String)
	}
	return command, json.RawMessage(resultSchema), nil
}

// The host is the public command facade because invocation must observe its
// process-local readiness/catalog snapshot. Remaining operations delegate to
// the repository that owns durable command state.
func (host *Host) ClaimServiceCommand(ctx context.Context, credential session.Credential) (*ServiceCommand, error) {
	return host.repository.ClaimServiceCommand(ctx, credential)
}

func (host *Host) CancelServiceCommand(ctx context.Context, actor session.Session, commandID string) (ServiceCommand, error) {
	return host.repository.CancelServiceCommand(ctx, actor, commandID)
}

func (host *Host) AbandonServiceCommand(ctx context.Context, actor session.Session, commandID string, request AbandonServiceCommandRequest) (AbandonServiceCommandResult, error) {
	return host.repository.AbandonServiceCommand(ctx, actor, commandID, request)
}

func (host *Host) RecordServiceCommandCancel(ctx context.Context, serviceID, serviceSessionID, targetID string, request RecordServiceCommandCancelRequest) (RecordServiceCommandCancelResult, error) {
	return host.repository.RecordServiceCommandCancel(ctx, serviceID, serviceSessionID, targetID, request)
}

func (host *Host) ReportServiceCommandResult(
	ctx context.Context,
	credential session.Credential,
	commandID string,
	request ReportServiceCommandRequest,
) (ServiceCommand, error) {
	return host.repository.ReportServiceCommandResult(ctx, credential, commandID, request)
}

func (host *Host) ReportServiceCommandEvidence(ctx context.Context, credential session.Credential, commandID string, request ReportServiceCommandRequest) (ServiceCommandReportResult, error) {
	return host.repository.ReportServiceCommandEvidence(ctx, credential, commandID, request)
}

func (host *Host) GetServiceCommand(ctx context.Context, actor session.Session, commandID string) (ServiceCommand, error) {
	return host.repository.GetServiceCommand(ctx, actor, commandID)
}

func (host *Host) ListServiceCommands(
	ctx context.Context,
	actor session.Session,
	afterSequence int64,
	limit int,
) (ServiceCommandPage, error) {
	return host.repository.ListServiceCommands(ctx, actor, afterSequence, limit)
}

func (host *Host) ListServiceCommandsOrdered(ctx context.Context, actor session.Session, options ServiceCommandListOptions) (ServiceCommandPage, error) {
	return host.repository.ListServiceCommandsOrdered(ctx, actor, options)
}
