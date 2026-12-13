package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
)

type CreateWorkerRequest struct {
	Kind           string          `json:"kind"`
	Args           json.RawMessage `json:"args"`
	IdempotencyKey string          `json:"idempotency_key"`
}

type CreateWorkerArgs struct {
	Autocompact any     `json:"autocompact"`
	Host        string  `json:"host"`
	Template    string  `json:"template"`
	Folder      string  `json:"folder"`
	Model       string  `json:"model"`
	Effort      *string `json:"effort"`
	DisplayName string  `json:"display_name"`
	Description string  `json:"description"`
}

type AddExistingWorkerArgs struct {
	Autocompact  any    `json:"autocompact"`
	Host         string `json:"host"`
	Template     string `json:"template"`
	Adapter      string `json:"adapter"`
	Conversation string `json:"conversation"`
	DisplayName  string `json:"display_name"`
	Description  string `json:"description"`
}

// WorkerAdmission is the plain directory/template snapshot resolved by HTTP.
// Live target-session admission is rechecked inside the room transaction.
type WorkerAdmission struct {
	Host            HostRef
	HostName        string
	ConnectedHosts  []HostRef
	TemplateAdapter string
}

type WorkerCommandRequest struct {
	Kind           string          `json:"kind"`
	Args           json.RawMessage `json:"args"`
	IdempotencyKey string          `json:"idempotency_key"`
}

type WorkerCommandSender struct {
	Kind     string  `json:"kind"`
	MemberID *string `json:"member_id"`
}

type WorkerCommand struct {
	CommandID  string              `json:"command_id"`
	MemberID   string              `json:"member_id"`
	Kind       string              `json:"kind"`
	Args       json.RawMessage     `json:"args"`
	Sender     WorkerCommandSender `json:"sender"`
	State      string              `json:"state"`
	ResultText *string             `json:"result_text"`
	Result     json.RawMessage     `json:"result,omitempty"`
	CreatedAt  time.Time           `json:"created_at"`
	FinishedAt *time.Time          `json:"finished_at"`
}

type CreateWorkerResponse struct {
	MemberID string        `json:"member_id"`
	Command  WorkerCommand `json:"command"`
}

type WorkerCommandPage struct {
	Items   []WorkerCommand `json:"items"`
	HasMore bool            `json:"has_more"`
}

type OpenCommand struct {
	Command    WorkerCommand `json:"command"`
	MemberName string        `json:"member_name"`
}

type OpenCommandPage struct {
	Items   []OpenCommand `json:"items"`
	HasMore bool          `json:"has_more"`
}

type HostCommand struct {
	CommandID string          `json:"command_id"`
	MemberID  string          `json:"member_id"`
	Kind      string          `json:"kind"`
	Args      json.RawMessage `json:"args"`
	CreatedAt time.Time       `json:"created_at"`
}

type WorkerCommandResult struct {
	Outcome string          `json:"outcome"`
	Text    string          `json:"text"`
	Result  json.RawMessage `json:"result,omitempty"`
}

const workerCommandSelect = `SELECT command_id,member_id,kind,args_json,sender_kind,sender_member_id,state,result_text,result_json,created_at_us,updated_at_us FROM worker_commands`

func scanWorkerCommand(row interface{ Scan(...any) error }, extra ...any) (WorkerCommand, error) {
	var command WorkerCommand
	var sender, text, result sql.NullString
	var args string
	var created, updated int64
	fields := []any{&command.CommandID, &command.MemberID, &command.Kind, &args, &command.Sender.Kind, &sender, &command.State, &text, &result, &created, &updated}
	err := row.Scan(append(fields, extra...)...)
	if err != nil {
		return WorkerCommand{}, err
	}
	command.Args = json.RawMessage(args)
	if sender.Valid {
		command.Sender.MemberID = &sender.String
	}
	if text.Valid {
		command.ResultText = &text.String
	}
	if result.Valid {
		command.Result = json.RawMessage(result.String)
	}
	command.CreatedAt = time.UnixMicro(created).UTC()
	if command.State != "pending" {
		at := time.UnixMicro(updated).UTC()
		command.FinishedAt = &at
	}
	return command, nil
}

func authorizeWorkerCommandTx(ctx context.Context, r *Repository, tx *sql.Tx, actor Actor) error {
	if err := r.authorizeRoomAdmin(ctx, tx, actor, false); err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, ErrMemberDismissed) {
			return workerError(403, "forbidden", "You can't control this worker.")
		}
		return err
	}
	return nil
}

// AuthorizeWorkerCommands applies the same durable caller check used by command
// admission before HTTP request validation. Admission checks it again in its
// write transaction so a concurrent authority change cannot admit a command.
func (r *Repository) AuthorizeWorkerCommands(ctx context.Context, actor Actor) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return authorizeWorkerCommandTx(ctx, r, tx, actor)
}

func workerSender(actor Actor) WorkerCommandSender {
	if actor.MemberID != "" {
		id := actor.MemberID
		return WorkerCommandSender{Kind: "member", MemberID: &id}
	}
	return WorkerCommandSender{Kind: "operator"}
}

func replayWorkerCommandTx(ctx context.Context, tx *sql.Tx, actor Actor, key string) (WorkerCommand, bool, error) {
	sender := workerSender(actor)
	command, err := scanWorkerCommand(tx.QueryRowContext(ctx, workerCommandSelect+` WHERE sender_kind=? AND sender_member_id IS ? AND idempotency_key=?`, sender.Kind, sender.MemberID, key))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerCommand{}, false, nil
	}
	return command, err == nil, err
}

func (r *Repository) liveWorkerHostSessionTx(ctx context.Context, tx *sql.Tx, hostID string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT s.session_id FROM plugin_service_current_sessions c
JOIN plugin_service_sessions s ON s.session_id=c.session_id AND s.service_id=c.service_id
JOIN plugin_enablements e ON e.service_id=s.service_id
WHERE c.service_id=? AND s.server_instance_id=? AND s.status='active' AND s.expires_at_us>?
AND e.enabled=1 AND e.revision=s.enablement_revision`, hostID, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (r *Repository) insertWorkerCommandTx(ctx context.Context, tx *sql.Tx, actor Actor, memberID, kind, key string, args json.RawMessage, hostID, admitted string, from *WorkerSubject) (WorkerCommand, error) {
	id, err := r.generateID("cmd")
	if err != nil {
		return WorkerCommand{}, err
	}
	return r.insertWorkerCommandWithIDTx(ctx, tx, actor, id, memberID, kind, key, args, hostID, admitted, from)
}

func (r *Repository) insertWorkerCommandWithIDTx(ctx context.Context, tx *sql.Tx, actor Actor, id, memberID, kind, key string, args json.RawMessage, hostID, admitted string, from *WorkerSubject) (WorkerCommand, error) {
	sender := workerSender(actor)
	var namespace, value any
	if from != nil {
		namespace, value = from.Namespace, from.Value
	}
	now := r.now().UnixMicro()
	_, err := tx.ExecContext(ctx, `INSERT INTO worker_commands(command_id,member_id,kind,args_json,
rebind_from_namespace,rebind_from_value,sender_kind,sender_member_id,idempotency_key,state,target_host_id,admitted_session_id,created_at_us,updated_at_us)
VALUES(?,?,?,?,?,?,?,?,?,'pending',?,?,?,?)`, id, memberID, kind, string(args), namespace, value, sender.Kind, sender.MemberID, key, nullableText(hostID), nullableText(admitted), now, now)
	if err != nil {
		return WorkerCommand{}, fmt.Errorf("insert worker command: %w", err)
	}
	return scanWorkerCommand(tx.QueryRowContext(ctx, workerCommandSelect+` WHERE command_id=?`, id))
}

func (r *Repository) appendWorkerCommandEventTx(ctx context.Context, tx *sql.Tx, actor Actor, command WorkerCommand, hostID string) error {
	seq, err := r.appendEventSequence(ctx, tx, actor, "worker.command", "member", command.MemberID, nil)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE durable_events SET correlation_id=?,target_service_id=? WHERE sequence=?`, command.CommandID, nullableText(hostID), seq)
	return err
}

func (r *Repository) finishWorkerCommandTx(ctx context.Context, tx *sql.Tx, id string, result WorkerCommandResult) (WorkerCommand, error) {
	var structured any
	if len(result.Result) > 0 {
		structured = string(result.Result)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE worker_commands SET state=?,result_text=?,result_json=?,updated_at_us=max(updated_at_us,?) WHERE command_id=?`, result.Outcome, result.Text, structured, r.now().UnixMicro(), id); err != nil {
		return WorkerCommand{}, err
	}
	return scanWorkerCommand(tx.QueryRowContext(ctx, workerCommandSelect+` WHERE command_id=?`, id))
}

func validWorkerName(name string) bool {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) < 1 || utf8.RuneCountInString(name) > 64 {
		return false
	}
	for _, ch := range name {
		if unicode.IsControl(ch) {
			return false
		}
	}
	return true
}

func (r *Repository) CreateWorker(ctx context.Context, actor Actor, request CreateWorkerRequest, admission WorkerAdmission) (CreateWorkerResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var response CreateWorkerResponse
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := authorizeWorkerCommandTx(ctx, r, tx, actor); err != nil {
			return err
		}
		if command, found, err := replayWorkerCommandTx(ctx, tx, actor, request.IdempotencyKey); err != nil {
			return err
		} else if found {
			response = CreateWorkerResponse{MemberID: command.MemberID, Command: command}
			return nil
		}
		var args struct {
			Host         string `json:"host"`
			Template     string `json:"template"`
			Adapter      string `json:"adapter"`
			Conversation string `json:"conversation"`
			DisplayName  string `json:"display_name"`
			Description  string `json:"description"`
		}
		if err := json.Unmarshal(request.Args, &args); err != nil {
			return workerError(400, "invalid_request", "args is invalid")
		}
		connected := false
		for _, host := range admission.ConnectedHosts {
			current, err := r.liveWorkerHostSessionTx(ctx, tx, host.HostID)
			if err != nil {
				return err
			}
			connected = connected || current != ""
		}
		if !connected {
			return workerError(409, "no_host", "No worker host is connected.")
		}
		if admission.Host.HostID != args.Host || len(admission.Host.Adapters) == 0 {
			return workerError(422, "unknown_value", "Unknown host: "+args.Host+".")
		}
		admitted, err := r.liveWorkerHostSessionTx(ctx, tx, args.Host)
		if err != nil {
			return err
		}
		if admitted == "" {
			return workerError(409, "host_not_connected", "The host "+admission.HostName+" isn't connected.")
		}
		if !validWorkerName(args.DisplayName) {
			return workerError(422, "input_invalid", "Names must be 1–64 characters with no control characters.")
		}
		var nameTaken bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM members WHERE status='active' AND display_name=?)`, args.DisplayName).Scan(&nameTaken); err != nil {
			return err
		}
		if nameTaken {
			return workerError(409, "name_taken", "A member called "+args.DisplayName+" already exists.")
		}
		if admission.TemplateAdapter == "" {
			return workerError(422, "unknown_value", "Unknown template: "+args.Template+".")
		}
		appNames := map[string]string{"claude-stream-json": "Claude Code", "codex-app-server": "Codex", "copilot-acp": "Copilot", "opencode-service": "OpenCode", "antigravity-acp": "Antigravity"}
		namespace, ok := admission.Host.Adapters[admission.TemplateAdapter]
		if !ok {
			return workerError(409, "adapter_unavailable", "The host "+admission.HostName+" can't run "+appNames[admission.TemplateAdapter]+" workers.")
		}
		// The latest report is read at the same write serialization point as admission.
		var reportData []byte
		reportErr := tx.QueryRowContext(ctx, `SELECT adapters_json FROM host_reports WHERE host_id=?`, args.Host).Scan(&reportData)
		if reportErr != nil && !errors.Is(reportErr, sql.ErrNoRows) {
			return reportErr
		}
		if reportErr == nil {
			var adapters []AdapterCapabilities
			if err := json.Unmarshal(reportData, &adapters); err != nil {
				return err
			}
			for _, item := range adapters {
				if item.Adapter == admission.TemplateAdapter && !item.Available {
					app := appNames[admission.TemplateAdapter]
					return workerError(409, "adapter_unavailable", app+" isn't available on "+admission.HostName+": "+item.UnavailableReason)
				}
			}
		}
		if request.Kind == "add_existing" {
			if args.Adapter != admission.TemplateAdapter {
				return workerError(422, "input_invalid", "The template "+args.Template+" is for "+appNames[admission.TemplateAdapter]+", not "+appNames[args.Adapter]+".")
			}
			var name string
			err := tx.QueryRowContext(ctx, `SELECT m.display_name FROM agent_members a JOIN members m ON m.member_id=a.member_id WHERE a.connector_namespace=? AND a.connector_subject_value=? AND a.retired_at_us IS NULL`, namespace, args.Conversation).Scan(&name)
			if err == nil {
				return workerError(409, "conversation_in_room", "This conversation is already in the room as "+name+".")
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		commandID, err := r.generateID("cmd")
		if err != nil {
			return err
		}
		subject := WorkerSubject{Namespace: namespace, Value: args.Conversation}
		var from *WorkerSubject
		if request.Kind == "create" {
			subject.Value = "pending:" + commandID
			from = &subject
		}
		// Direct insert, never adopt another live member through find-or-create.
		memberID, err := r.generateID("mem")
		if err != nil {
			return err
		}
		now := r.now().UnixMicro()
		if _, err := tx.ExecContext(ctx, `INSERT INTO members(member_id,kind,display_name,description,status,created_at_us,updated_at_us) VALUES(?,'agent',?,?,'active',?,?)`, memberID, args.DisplayName, nullableText(args.Description), now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO agent_members(member_id,connector_namespace,connector_subject_value,control_mode) VALUES(?,?,?,'managed')`, memberID, subject.Namespace, subject.Value); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cohort_members(channel_id,member_id,added_at_us) SELECT channel_id,?,? FROM channels WHERE is_global=1`, memberID, now); err != nil {
			return err
		}
		one := int64(1)
		if err := r.appendEvent(ctx, tx, actor, "member.created", "member", memberID, &one); err != nil {
			return err
		}
		command, err := r.insertWorkerCommandWithIDTx(ctx, tx, actor, commandID, memberID, request.Kind, request.IdempotencyKey, request.Args, args.Host, admitted, from)
		if err != nil {
			return err
		}
		if err := r.appendWorkerCommandEventTx(ctx, tx, actor, command, args.Host); err != nil {
			return err
		}
		response = CreateWorkerResponse{MemberID: memberID, Command: command}
		return nil
	})
	if err == nil {
		r.syncLiveMemberAfterCommitLocked(ctx, response.MemberID, true)
	}
	return response, err
}

type workerCutoff struct {
	outcome DismissalOutcome
	revoked []string
}

func (r *Repository) publishWorkerCutoffsLocked(ctx context.Context, cutoffs []workerCutoff) {
	for _, cutoff := range cutoffs {
		r.afterCutoffLocked(ctx, cutoff.outcome, cutoff.revoked, endedByDismissal)
	}
}

func (r *Repository) notifyWorkerCutoffs(cutoffs *[]workerCutoff) {
	for _, cutoff := range *cutoffs {
		id := cutoff.outcome.Member.ID
		r.memberDismissed(&id)
	}
}

func (r *Repository) dismissBySystemTx(ctx context.Context, tx *sql.Tx, memberID, commandID string) (workerCutoff, error) {
	member, err := getMemberTx(ctx, tx, memberID, "")
	if err != nil {
		return workerCutoff{}, err
	}
	if member.Membership != MemberActive {
		return workerCutoff{}, nil
	}
	outcome, revoked, err := r.cutoffTx(ctx, tx, Actor{}, member, "system", "system", nil, false, commandID)
	return workerCutoff{outcome: outcome, revoked: revoked}, err
}

func (r *Repository) CreateWorkerCommand(ctx context.Context, actor Actor, memberID string, request WorkerCommandRequest) (WorkerCommand, error) {
	var committed []workerCutoff
	defer r.notifyWorkerCutoffs(&committed)
	r.mu.Lock()
	defer r.mu.Unlock()
	var command WorkerCommand
	var cutoffs []workerCutoff
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := authorizeWorkerCommandTx(ctx, r, tx, actor); err != nil {
			return err
		}
		if recorded, found, err := replayWorkerCommandTx(ctx, tx, actor, request.IdempotencyKey); err != nil {
			return err
		} else if found {
			command = recorded
			return nil
		}
		var err error
		command, cutoffs, err = r.createWorkerCommandTx(ctx, tx, actor, memberID, request)
		return err
	})
	if err == nil {
		committed = cutoffs
		r.publishWorkerCutoffsLocked(ctx, cutoffs)
		if len(cutoffs) == 0 {
			r.syncLiveMemberAfterCommitLocked(ctx, memberID, true)
		}
	}
	return command, err
}

// createWorkerCommandTx admits a validated command and its room effects in the
// caller's transaction. The caller publishes cutoff effects after commit.
func (r *Repository) createWorkerCommandTx(ctx context.Context, tx *sql.Tx, actor Actor, memberID string, request WorkerCommandRequest) (WorkerCommand, []workerCutoff, error) {
	var cutoffs []workerCutoff
	member, err := reportMemberTx(ctx, tx, memberID)
	if err != nil {
		return WorkerCommand{}, nil, err
	}
	var mode string
	if err := tx.QueryRowContext(ctx, `SELECT control_mode FROM agent_members WHERE member_id=?`, memberID).Scan(&mode); err != nil {
		return WorkerCommand{}, nil, err
	}
	roomKind := request.Kind == "pause" || request.Kind == "resume"
	if mode == "byoc" && !roomKind && request.Kind != "remove" {
		return WorkerCommand{}, nil, workerError(409, "byoc_worker", "This agent runs outside Teamup. Start or stop it in its own app.")
	}
	var target, admitted string
	if !roomKind && mode == "managed" {
		err := tx.QueryRowContext(ctx, `SELECT coalesce(
(SELECT host_id FROM worker_reports WHERE member_id=?),
(SELECT target_host_id FROM worker_commands WHERE member_id=? AND kind IN ('create','add_existing') ORDER BY created_at_us,command_id LIMIT 1))`, memberID, memberID).Scan(&target)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return WorkerCommand{}, nil, err
		}
		admitted, err = r.liveWorkerHostSessionTx(ctx, tx, target)
		if err != nil {
			return WorkerCommand{}, nil, err
		}
		if admitted == "" && request.Kind != "remove" {
			return WorkerCommand{}, nil, workerError(409, "host_offline", "The worker's host is offline.")
		}
	}
	var from *WorkerSubject
	if request.Kind == "clear" {
		from = &WorkerSubject{Namespace: member.ConnectorNamespace, Value: member.ConnectorSubjectValue}
	}
	command, err := r.insertWorkerCommandTx(ctx, tx, actor, memberID, request.Kind, request.IdempotencyKey, request.Args, target, admitted, from)
	if err != nil {
		return WorkerCommand{}, nil, err
	}
	if roomKind {
		if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET mail_paused=? WHERE member_id=?`, request.Kind == "pause", memberID); err != nil {
			return WorkerCommand{}, nil, err
		}
		command, err = r.finishWorkerCommandTx(ctx, tx, command.CommandID, WorkerCommandResult{Outcome: "done", Text: ""})
		if err != nil {
			return WorkerCommand{}, nil, err
		}
	} else if request.Kind == "remove" {
		outcome, revoked, err := r.cutoffTx(ctx, tx, actor, member, "remove", actorScope(actor), nil, false, command.CommandID)
		cutoff := workerCutoff{outcome: outcome, revoked: revoked}
		if err != nil {
			return WorkerCommand{}, nil, err
		}
		cutoffs = append(cutoffs, cutoff)
		if mode == "byoc" {
			command, err = r.finishWorkerCommandTx(ctx, tx, command.CommandID, WorkerCommandResult{Outcome: "done", Text: "", Result: json.RawMessage(`{"type":"remove","conversation":"unchanged"}`)})
			if err != nil {
				return WorkerCommand{}, nil, err
			}
		}
	}
	if err := r.appendWorkerCommandEventTx(ctx, tx, actor, command, target); err != nil {
		return WorkerCommand{}, nil, err
	}
	return command, cutoffs, nil
}

func (r *Repository) ListWorkerCommands(ctx context.Context, actor Actor, memberID string, limit int, before string) (WorkerCommandPage, error) {
	open, err := r.listWorkerCommands(ctx, actor, memberID, false, limit, before)
	page := WorkerCommandPage{Items: []WorkerCommand{}, HasMore: open.HasMore}
	for _, item := range open.Items {
		page.Items = append(page.Items, item.Command)
	}
	return page, err
}

func (r *Repository) ListOpenWorkerCommands(ctx context.Context, actor Actor, limit int, before string) (OpenCommandPage, error) {
	return r.listWorkerCommands(ctx, actor, "", true, limit, before)
}

// Role, member (history only), bounds and cursor, then a single ordered
// read. A closed command remains a valid cursor for the changing open set.
func (r *Repository) listWorkerCommands(ctx context.Context, actor Actor, memberID string, open bool, limit int, before string) (OpenCommandPage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	page := OpenCommandPage{Items: []OpenCommand{}}
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if err := authorizeWorkerCommandTx(ctx, r, tx, actor); err != nil {
		var refusal *WorkerError
		if open && errors.As(err, &refusal) && refusal.Status == 403 {
			return page, nil
		}
		return page, err
	}
	if !open {
		if _, err := getMemberTx(ctx, tx, memberID, ""); errors.Is(err, ErrNotFound) {
			return page, workerError(404, "not_found", "No such worker.")
		} else if err != nil {
			return page, err
		}
	}
	if limit < 1 || limit > 100 {
		return page, workerError(400, "invalid_request", "limit is invalid")
	}
	query := `SELECT c.command_id,c.member_id,c.kind,c.args_json,c.sender_kind,c.sender_member_id,c.state,c.result_text,c.result_json,c.created_at_us,c.updated_at_us,m.display_name FROM worker_commands c JOIN members m ON m.member_id=c.member_id WHERE `
	var args []any
	if open {
		query += `(c.state='pending' OR (c.kind='remove' AND c.state='failed'))`
	} else {
		query += `c.member_id=?`
		args = append(args, memberID)
	}
	if before != "" {
		if identity.Validate(before, "cmd") != nil {
			return page, workerError(400, "invalid_request", "before is invalid")
		}
		var created int64
		cursorQuery := `SELECT created_at_us FROM worker_commands WHERE command_id=?`
		cursorArgs := []any{before}
		if !open {
			cursorQuery += ` AND member_id=?`
			cursorArgs = append(cursorArgs, memberID)
		}
		if err := tx.QueryRowContext(ctx, cursorQuery, cursorArgs...).Scan(&created); errors.Is(err, sql.ErrNoRows) {
			return page, workerError(400, "invalid_request", "before is invalid")
		} else if err != nil {
			return page, err
		}
		query += ` AND (c.created_at_us<? OR (c.created_at_us=? AND c.command_id<?))`
		args = append(args, created, created, before)
	}
	query += ` ORDER BY c.created_at_us DESC,c.command_id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		command, err := scanWorkerCommand(rows, &name)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, OpenCommand{Command: command, MemberName: name})
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
	}
	return page, nil
}

// GetWorkerCommand uses history's authorization and reads only the named
// member/command pair. Dismissal never removes command history.
func (r *Repository) GetWorkerCommand(ctx context.Context, actor Actor, memberID, commandID string) (WorkerCommand, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tx, err := r.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorkerCommand{}, err
	}
	defer tx.Rollback()
	if err := authorizeWorkerCommandTx(ctx, r, tx, actor); err != nil {
		return WorkerCommand{}, err
	}
	command, err := scanWorkerCommand(tx.QueryRowContext(ctx, workerCommandSelect+` WHERE command_id=? AND member_id=?`, commandID, memberID))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerCommand{}, workerError(404, "not_found", "No such command.")
	}
	return command, err
}

func (r *Repository) ListPendingHostCommands(ctx context.Context, actor Actor, host HostRef) ([]HostCommand, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := []HostCommand{}
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE worker_commands SET dispatched_session_id=? WHERE target_host_id=? AND state='pending'`, actor.SessionID, host.HostID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT command_id,member_id,kind,args_json,created_at_us FROM worker_commands WHERE target_host_id=? AND state='pending' AND dispatched_session_id=? ORDER BY created_at_us,command_id`, host.HostID, actor.SessionID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item HostCommand
			var args string
			var created int64
			if err := rows.Scan(&item.CommandID, &item.MemberID, &item.Kind, &args, &created); err != nil {
				return err
			}
			item.Args = json.RawMessage(args)
			item.CreatedAt = time.UnixMicro(created).UTC()
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func equalWorkerResult(command WorkerCommand, result WorkerCommandResult) bool {
	if command.State != result.Outcome || command.ResultText == nil || *command.ResultText != result.Text {
		return false
	}
	var a, b any
	if len(command.Result) > 0 {
		if json.Unmarshal(command.Result, &a) != nil {
			return false
		}
	}
	if len(result.Result) > 0 {
		if json.Unmarshal(result.Result, &b) != nil {
			return false
		}
	}
	return reflect.DeepEqual(a, b)
}

func (r *Repository) ApplyWorkerResult(ctx context.Context, actor Actor, host HostRef, commandID string, result WorkerCommandResult) error {
	var committed []workerCutoff
	defer r.notifyWorkerCutoffs(&committed)
	r.mu.Lock()
	defer r.mu.Unlock()
	var cutoffs []workerCutoff
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
			return err
		}
		command, err := scanWorkerCommand(tx.QueryRowContext(ctx, workerCommandSelect+` WHERE command_id=?`, commandID))
		if errors.Is(err, sql.ErrNoRows) {
			return workerError(404, "not_found", "No such command.")
		}
		if err != nil {
			return err
		}
		var target sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT target_host_id FROM worker_commands WHERE command_id=?`, commandID).Scan(&target); err != nil {
			return err
		}
		if target.String != host.HostID {
			return workerError(409, "not_this_host", "This command was sent to another host.")
		}
		if equalWorkerResult(command, result) {
			return nil
		}
		if command.State != "pending" && command.State != "unknown" && !(command.Kind == "remove" && command.State == "failed" && result.Outcome == "done") {
			return workerError(409, "result_conflict", "This command already has a different result.")
		}
		command, err = r.finishWorkerCommandTx(ctx, tx, commandID, result)
		if err != nil {
			return err
		}
		if (command.Kind == "create" || command.Kind == "add_existing") && (result.Outcome == "failed" || result.Outcome == "refused") {
			cutoff, err := r.dismissBySystemTx(ctx, tx, command.MemberID, command.CommandID)
			if err != nil {
				return err
			}
			if cutoff.outcome.Member.ID != "" {
				cutoffs = append(cutoffs, cutoff)
			}
		}
		return r.appendWorkerCommandEventTx(ctx, tx, actor, command, host.HostID)
	})
	if err == nil {
		committed = cutoffs
		r.publishWorkerCutoffsLocked(ctx, cutoffs)
	}
	return err
}

// ExpireHostCommands consumes the committed session-end fact, without calling
// plugins or inferring worker state. A later admission/re-list always survives.
func (r *Repository) ExpireHostCommands(ctx context.Context, hostID, sessionID string) error {
	var committed []workerCutoff
	defer r.notifyWorkerCutoffs(&committed)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endWorkerViewHostSessionLocked(hostID, sessionID)
	var cutoffs []workerCutoff
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, workerCommandSelect+` WHERE target_host_id=? AND state='pending' AND kind<>'remove'
AND (dispatched_session_id=? OR (kind IN ('create','add_existing') AND admitted_session_id=? AND dispatched_session_id IS NULL)) ORDER BY created_at_us,command_id`, hostID, sessionID, sessionID)
		if err != nil {
			return err
		}
		var commands []WorkerCommand
		for rows.Next() {
			command, err := scanWorkerCommand(rows)
			if err != nil {
				rows.Close()
				return err
			}
			commands = append(commands, command)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, command := range commands {
			var dispatched sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT dispatched_session_id FROM worker_commands WHERE command_id=?`, command.CommandID).Scan(&dispatched); err != nil {
				return err
			}
			result := WorkerCommandResult{Outcome: "unknown", Text: "The host went offline during this command."}
			if !dispatched.Valid {
				result = WorkerCommandResult{Outcome: "failed", Text: "The host went offline before the worker was created."}
				cutoff, err := r.dismissBySystemTx(ctx, tx, command.MemberID, command.CommandID)
				if err != nil {
					return err
				}
				if cutoff.outcome.Member.ID != "" {
					cutoffs = append(cutoffs, cutoff)
				}
			}
			command, err = r.finishWorkerCommandTx(ctx, tx, command.CommandID, result)
			if err != nil {
				return err
			}
			if err := r.appendWorkerCommandEventTx(ctx, tx, Actor{}, command, hostID); err != nil {
				return err
			}
		}
		return r.appendEvent(ctx, tx, Actor{}, "host.updated", "host", hostID, nil)
	})
	if err == nil {
		committed = cutoffs
		r.publishWorkerCutoffsLocked(ctx, cutoffs)
	}
	return err
}
