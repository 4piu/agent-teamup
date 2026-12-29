package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/session"
)

// HostRef contains only the running manifest values resolved by the HTTP layer.
type HostRef struct {
	HostID   string
	Adapters map[string]string
}

type WorkerError struct {
	Status  int
	Code    string
	Message string
}

func (err *WorkerError) Error() string { return err.Message }

func workerError(status int, code, message string) error {
	return &WorkerError{Status: status, Code: code, Message: message}
}

type WorkerSubject struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

type WorkerRebind struct {
	CommandID string        `json:"command_id"`
	Subject   WorkerSubject `json:"subject"`
}

type WorkerContext struct {
	UsedTokens   int64  `json:"used_tokens"`
	WindowTokens *int64 `json:"window_tokens"`
}

type RuntimeLimitWindow struct {
	BucketID      string     `json:"bucket_id"`
	BucketLabel   *string    `json:"bucket_label"`
	Slot          string     `json:"slot"`
	Kind          string     `json:"kind"`
	WindowMinutes int        `json:"window_minutes"`
	UsedPercent   float64    `json:"used_percent"`
	ResetsAt      *time.Time `json:"resets_at"`
	ObservedAt    time.Time  `json:"observed_at"`
	Source        string     `json:"source"`
	Historical    bool       `json:"historical"`
}

type WorkerReport struct {
	AppProcess      *localruntime.ProcessIdentity `json:"app_process"`
	Autocompact     any                           `json:"autocompact"`
	Adapter         string                        `json:"adapter"`
	State           string                        `json:"state"`
	SubState        *string                       `json:"sub_state"`
	Reason          *string                       `json:"reason"`
	ReasonDetail    *string                       `json:"reason_detail"`
	Model           *string                       `json:"model"`
	Effort          *string                       `json:"effort"`
	Context         *WorkerContext                `json:"context"`
	Limits          []RuntimeLimitWindow          `json:"limits"`
	ResumesAt       *time.Time                    `json:"resumes_at"`
	RecoveringSince *time.Time                    `json:"recovering_since"`
	// BackgroundTasks counts the background tasks the app tracks and will wake
	// the agent for (0-10000); 0 in every state but running.
	BackgroundTasks int           `json:"background_tasks"`
	Rebind          *WorkerRebind `json:"rebind,omitempty"`
}

// Worker is the display-only projection of the latest accepted report.
type Worker struct {
	Activity     *WorkerActivity      `json:"activity"`
	Autocompact  any                  `json:"autocompact"`
	Adapter      string               `json:"adapter"`
	State        string               `json:"state"`
	SubState     *string              `json:"sub_state"`
	Reason       *string              `json:"reason"`
	ReasonDetail *string              `json:"reason_detail"`
	HostID       string               `json:"host_id"`
	Model        *string              `json:"model"`
	Effort       *string              `json:"effort"`
	Context      *WorkerContext       `json:"context"`
	Limits       []RuntimeLimitWindow `json:"limits"`
	ResumesAt    *time.Time           `json:"resumes_at"`
	ReportedAt   time.Time            `json:"reported_at"`
	// backgroundTasks is read by the idle pass; it is not part of the projection.
	backgroundTasks int
}

type workerReportDetail struct {
	AppProcess      *localruntime.ProcessIdentity `json:"app_process"`
	Autocompact     any                           `json:"autocompact"`
	Model           *string                       `json:"model"`
	Effort          *string                       `json:"effort"`
	Context         *WorkerContext                `json:"context"`
	Limits          []RuntimeLimitWindow          `json:"limits"`
	ResumesAt       *time.Time                    `json:"resumes_at"`
	RecoveringSince *time.Time                    `json:"recovering_since"`
	BackgroundTasks int                           `json:"background_tasks"`
}

type WorkerModelChoice struct {
	Model   string   `json:"model"`
	Efforts []string `json:"efforts"`
}

type WorkerCandidate struct {
	Conversation string `json:"conversation"`
	Title        string `json:"title"`
	Folder       string `json:"folder"`
}

type AdapterActionCapabilities struct {
	Compact     bool `json:"compact"`
	StopTask    bool `json:"stop_task"`
	ChangeModel bool `json:"change_model"`
}
type AutocompactRange struct {
	Min int64 `json:"min"`
	Max int64 `json:"max"`
}
type AdapterCapabilities struct {
	Available         bool                      `json:"available"`
	UnavailableReason string                    `json:"unavailable_reason,omitempty"`
	Capabilities      AdapterActionCapabilities `json:"capabilities"`
	Autocompact       *AutocompactRange         `json:"autocompact,omitempty"`
	Adapter           string                    `json:"adapter"`
	Models            []WorkerModelChoice       `json:"models"`
	DefaultModel      *string                   `json:"default_model"`
	DefaultEffort     *string                   `json:"default_effort"`
	RemoveOptions     []string                  `json:"remove_options"`
	Candidates        []WorkerCandidate         `json:"candidates"`
}

type CapabilityReport struct {
	DefaultFolder string                `json:"default_folder"`
	Adapters      []AdapterCapabilities `json:"adapters"`
}

type HostReportRecord struct {
	Report     *CapabilityReport
	ReportedAt *time.Time
}

// authorizeHostTx rechecks the authenticated session at the write serialization
// point. Host identity and manifest declarations come only from HostDirectory.
func (r *Repository) authorizeHostTx(ctx context.Context, tx *sql.Tx, actor Actor, host HostRef) error {
	if actor.Role != session.RoleService || actor.ServiceID != host.HostID || len(host.Adapters) == 0 || identity.Validate(host.HostID, "svc") != nil {
		return workerError(403, "not_a_host", "Only a worker host can send this.")
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c ON c.service_id=s.service_id AND c.session_id=s.session_id
JOIN plugin_enablements e ON e.service_id=s.service_id
WHERE s.session_id=? AND s.service_id=? AND s.server_instance_id=? AND s.status='active'
  AND s.expires_at_us>? AND e.enabled=1 AND e.revision=s.enablement_revision)`,
		actor.SessionID, host.HostID, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&allowed)
	if err != nil {
		return fmt.Errorf("authorize host session: %w", err)
	}
	if !allowed {
		return workerError(403, "not_a_host", "Only a worker host can send this.")
	}
	return nil
}

func (r *Repository) PutHostReport(ctx context.Context, actor Actor, host HostRef, report CapabilityReport) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
			return err
		}
		stored, err := hostReportTx(ctx, tx, host.HostID)
		if err != nil {
			return err
		}
		changed := hostReportChanged(stored, report)
		adapters, err := json.Marshal(report.Adapters)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO host_reports(host_id,default_folder,adapters_json,reported_at_us)
VALUES(?,?,?,?) ON CONFLICT(host_id) DO UPDATE SET default_folder=excluded.default_folder,adapters_json=excluded.adapters_json,reported_at_us=excluded.reported_at_us`,
			host.HostID, report.DefaultFolder, string(adapters), r.now().UnixMicro()); err != nil {
			return fmt.Errorf("store host report: %w", err)
		}
		if !changed {
			return nil
		}
		return r.appendEvent(ctx, tx, actor, "host.updated", "host", host.HostID, nil)
	})
}

// hostReportChanged reports whether the capability report differs from the
// stored one. Candidates compare as a set, so a reorder is not a
// change.
func hostReportChanged(stored *CapabilityReport, report CapabilityReport) bool {
	if stored == nil {
		return true
	}
	return canonicalHostReport(*stored) != canonicalHostReport(report)
}

func canonicalHostReport(report CapabilityReport) string {
	adapters := make([]AdapterCapabilities, len(report.Adapters))
	copy(adapters, report.Adapters)
	for i := range adapters {
		candidates := append([]WorkerCandidate(nil), adapters[i].Candidates...)
		sort.Slice(candidates, func(a, b int) bool {
			x, y := candidates[a], candidates[b]
			if x.Conversation != y.Conversation {
				return x.Conversation < y.Conversation
			}
			if x.Title != y.Title {
				return x.Title < y.Title
			}
			return x.Folder < y.Folder
		})
		adapters[i].Candidates = candidates
	}
	data, _ := json.Marshal(CapabilityReport{DefaultFolder: report.DefaultFolder, Adapters: adapters})
	return string(data)
}

// workerReportKey is the part of a report that makes a new worker.state hint
// : state, sub-state, reason, model, effort and the set of
// usage windows and resume time. Observation time, context and adapter alone do not change it.
// Reports are compared by this opaque key, so the diff never reads a worker's
// state as a decision of its own.
func workerReportKey(state string, subState, reason, model, effort *string, limits []RuntimeLimitWindow, resumesAt *time.Time, backgroundTasks int) string {
	optional := func(value *string) string {
		if value == nil {
			return "-"
		}
		return "+" + *value
	}
	pairs := make([]string, 0, len(limits))
	for _, q := range limits {
		raw, _ := json.Marshal([]any{q.BucketID, q.Slot, q.Kind, q.WindowMinutes, q.UsedPercent, q.ResetsAt})
		pairs = append(pairs, string(raw))
	}
	sort.Strings(pairs)
	pairs = slices.Compact(pairs)
	key, err := json.Marshal([]any{state, optional(subState), optional(reason), optional(model), optional(effort), resumesAt, pairs, backgroundTasks})
	if err != nil {
		return ""
	}
	return string(key)
}

// workerReportIsNew is the only place that decides whether an accepted report
// appends a worker.state hint: it does when no report was stored,
// the report carries a rebind, or the stored and incoming change keys differ.
// It compares values and never interprets a state.
func workerReportIsNew(stored *Worker, report WorkerReport) bool {
	return stored == nil || report.Rebind != nil || storedWorkerKey(stored) != incomingWorkerKey(report)
}

func storedWorkerKey(w *Worker) string {
	return workerReportKey(w.State, w.SubState, w.Reason, w.Model, w.Effort, w.Limits, w.ResumesAt, w.backgroundTasks)
}

func incomingWorkerKey(r WorkerReport) string {
	return workerReportKey(r.State, r.SubState, r.Reason, r.Model, r.Effort, r.Limits, r.ResumesAt, r.BackgroundTasks)
}

// HostReports reads reports only for the host directory snapshot supplied by
// HTTP; stored reports are never evidence that a host is connected.
func hostReportTx(ctx context.Context, tx *sql.Tx, hostID string) (*CapabilityReport, error) {
	var data []byte
	var folder string
	err := tx.QueryRowContext(ctx, `SELECT default_folder,adapters_json FROM host_reports WHERE host_id=?`, hostID).Scan(&folder, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read host report: %w", err)
	}
	report := &CapabilityReport{DefaultFolder: folder}
	if err := json.Unmarshal(data, &report.Adapters); err != nil {
		return nil, fmt.Errorf("decode host report: %w", err)
	}
	return report, nil
}

func (r *Repository) HostReports(ctx context.Context, hosts []HostRef) (map[string]HostReportRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make(map[string]HostReportRecord, len(hosts))
	for _, host := range hosts {
		var data []byte
		var reported int64
		var folder string
		err := r.store.DB().QueryRowContext(ctx, `SELECT default_folder,adapters_json,reported_at_us FROM host_reports WHERE host_id=?`, host.HostID).Scan(&folder, &data, &reported)
		if errors.Is(err, sql.ErrNoRows) {
			result[host.HostID] = HostReportRecord{}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read host report: %w", err)
		}
		report := &CapabilityReport{DefaultFolder: folder}
		if err := json.Unmarshal(data, &report.Adapters); err != nil {
			return nil, fmt.Errorf("decode host report: %w", err)
		}
		at := time.UnixMicro(reported).UTC()
		result[host.HostID] = HostReportRecord{Report: report, ReportedAt: &at}
	}
	return result, nil
}

func (r *Repository) PutWorkerReport(ctx context.Context, actor Actor, host HostRef, memberID string, report WorkerReport) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.authorizeHostTx(ctx, tx, actor, host); err != nil {
			return err
		}
		if _, err := reportMemberTx(ctx, tx, memberID); err != nil {
			return err
		}

		if report.Rebind != nil {
			declared := false
			for _, namespace := range host.Adapters {
				declared = declared || namespace == report.Rebind.Subject.Namespace
			}
			if !declared {
				return workerError(409, "rebind_invalid", "That command can't change this worker's conversation.")
			}
			if err := rebindWorkerSubjectTx(ctx, tx, memberID, *report.Rebind); err != nil {
				return err
			}
		}
		stored, err := projectWorker(ctx, tx, memberID, r.now())
		if err != nil {
			return err
		}
		detail, err := json.Marshal(workerReportDetail{
			AppProcess: report.AppProcess, Autocompact: report.Autocompact, Model: report.Model, Effort: report.Effort,
			Context: report.Context, Limits: report.Limits, ResumesAt: report.ResumesAt, RecoveringSince: report.RecoveringSince,
			BackgroundTasks: report.BackgroundTasks,
		})
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO worker_reports(member_id,adapter,host_id,state,sub_state,reason,detail_json,reported_at_us)
VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(member_id) DO UPDATE SET adapter=excluded.adapter,host_id=excluded.host_id,state=excluded.state,
sub_state=excluded.sub_state,reason=excluded.reason,detail_json=excluded.detail_json,reported_at_us=excluded.reported_at_us`,
			memberID, report.Adapter, host.HostID, report.State, report.SubState, report.Reason, string(detail), r.now().UnixMicro()); err != nil {
			return fmt.Errorf("store worker report: %w", err)
		}
		r.trackQuietLocked(memberID, stored, report)
		if !workerReportIsNew(stored, report) {
			return nil
		}
		return r.appendEvent(ctx, tx, actor, "worker.state", "member", memberID, nil)
	})
	if err == nil {
		r.live.mu.Lock()
		if report.ReasonDetail == nil {
			delete(r.live.workerFailureDetails, memberID)
		} else {
			r.live.workerFailureDetails[memberID] = workerFailureDetail{host.HostID, actor.SessionID, *report.ReasonDetail}
		}
		r.live.mu.Unlock()
		r.syncLiveMemberAfterCommitLocked(ctx, memberID, true, true)
		r.scheduleIdlePass()
	}
	return err
}

func reportMemberTx(ctx context.Context, tx *sql.Tx, memberID string) (Member, error) {
	member, err := getMemberTx(ctx, tx, memberID, "")
	if errors.Is(err, ErrNotFound) || err == nil && member.Kind != MemberAgent {
		return Member{}, workerError(404, "not_found", "No such worker.")
	}
	if err != nil {
		return Member{}, err
	}
	if member.Membership != MemberActive {
		return Member{}, workerError(409, "member_removed", "The worker was removed.")
	}
	return member, nil
}

// The delivery update runs in the same transaction as the report and its durable hint.
func rebindWorkerSubjectTx(ctx context.Context, tx *sql.Tx, memberID string, rebind WorkerRebind) error {
	var commandMember, kind string
	var fromNamespace, fromValue sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT member_id,kind,rebind_from_namespace,rebind_from_value FROM worker_commands WHERE command_id=?`, rebind.CommandID).
		Scan(&commandMember, &kind, &fromNamespace, &fromValue)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (commandMember != memberID || kind != "create" && kind != "clear") {
		return workerError(409, "rebind_invalid", "That command can't change this worker's conversation.")
	}
	if err != nil {
		return fmt.Errorf("read rebind command: %w", err)
	}
	member, err := reportMemberTx(ctx, tx, memberID)
	if err != nil {
		return err
	}
	if member.ConnectorNamespace == rebind.Subject.Namespace && member.ConnectorSubjectValue == rebind.Subject.Value {
		return nil
	}
	if !fromNamespace.Valid || !fromValue.Valid || member.ConnectorNamespace != fromNamespace.String || member.ConnectorSubjectValue != fromValue.String {
		return workerError(409, "subject_conflict", "This agent moved to another conversation while the command ran.")
	}
	var occupied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM agent_members WHERE connector_namespace=? AND connector_subject_value=? AND retired_at_us IS NULL AND member_id<>?)`, rebind.Subject.Namespace, rebind.Subject.Value, memberID).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return workerError(409, "subject_conflict", "Another agent is already on this conversation.")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET connector_namespace=?,connector_subject_value=? WHERE member_id=?`, rebind.Subject.Namespace, rebind.Subject.Value, memberID); err != nil {
		return fmt.Errorf("rebind worker subject: %w", err)
	}
	return nil
}

func projectWorker(ctx context.Context, database queryer, memberID string, now time.Time) (*Worker, error) {
	workers, err := projectWorkers(ctx, database, []string{memberID}, now)
	if err != nil {
		return nil, err
	}
	return workers[memberID], nil
}

// projectWorkers reads the latest report of every given member in one
// statement; a member with no report has no entry.
func projectWorkers(ctx context.Context, database queryer, memberIDs []string, now time.Time) (map[string]*Worker, error) {
	result := make(map[string]*Worker, len(memberIDs))
	if len(memberIDs) == 0 {
		return result, nil
	}
	raw, err := json.Marshal(memberIDs)
	if err != nil {
		return nil, err
	}
	rows, err := database.QueryContext(ctx, `SELECT member_id,adapter,host_id,state,sub_state,reason,detail_json,reported_at_us FROM worker_reports WHERE member_id IN (SELECT value FROM json_each(?))`, string(raw))
	if err != nil {
		return nil, fmt.Errorf("project worker report: %w", err)
	}
	for rows.Next() {
		var id string
		var worker Worker
		var data []byte
		var reported int64
		if err := rows.Scan(&id, &worker.Adapter, &worker.HostID, &worker.State, &worker.SubState, &worker.Reason, &data, &reported); err != nil {
			rows.Close()
			return nil, fmt.Errorf("project worker report: %w", err)
		}
		var detail workerReportDetail
		if err := json.Unmarshal(data, &detail); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode worker report: %w", err)
		}
		worker.Model, worker.Effort, worker.Limits, worker.ResumesAt = detail.Model, detail.Effort, detail.Limits, detail.ResumesAt
		if worker.Limits == nil {
			worker.Limits = []RuntimeLimitWindow{}
		}
		for i := range worker.Limits {
			worker.Limits[i].Historical = now.Sub(worker.Limits[i].ObservedAt) > 15*time.Minute
		}
		worker.Context = detail.Context
		worker.backgroundTasks = detail.BackgroundTasks
		worker.Autocompact = detail.Autocompact
		worker.ReportedAt = time.UnixMicro(reported).UTC()
		result[id] = &worker
	}
	if err := closeRows(rows, "worker reports"); err != nil {
		return nil, err
	}
	return result, nil
}

// ManagedProcess is a room-internal measurement target, ordered by the roster.
type ManagedProcess struct {
	MemberID string
	Process  localruntime.ProcessIdentity
}

func (r *Repository) ManagedProcesses(ctx context.Context) ([]ManagedProcess, error) {
	rows, err := r.store.DB().QueryContext(ctx, `
 SELECT m.member_id, coalesce(json_extract(w.detail_json,'$.app_process'),'null')
 FROM members m JOIN agent_members a USING(member_id)
 LEFT JOIN worker_reports w USING(member_id)
 WHERE m.status='active' AND a.control_mode='managed'
 ORDER BY m.created_at_us,m.member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ManagedProcess
	for rows.Next() {
		var worker ManagedProcess
		var process string
		if err := rows.Scan(&worker.MemberID, &process); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(process), &worker.Process); err != nil {
			return nil, err
		}
		result = append(result, worker)
	}
	return result, rows.Err()
}
