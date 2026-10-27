package chat

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/activity"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/projectbackup"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

type Repository struct {
	store                      *storage.Store
	sessions                   *session.Manager
	clock                      Clock
	rateClock                  Clock
	entropy                    io.Reader
	live                       *liveHub
	mu                         sync.Mutex
	writeNow                   time.Time
	inWrite                    bool
	wroteEvent                 bool
	pendingTerminals           map[string]session.Session
	deliveryListAfterWatermark func()
	rates                      *commandRateLimiter
	drainRequested             atomic.Bool
	allowDismissedRejoin       atomic.Bool
	draining                   bool
	deletingChannels           map[string]struct{}
	messageReadAfterEnvelope   func()
	// cutoffFault fails the dismissal cutoff after a named step; tests only.
	cutoffFault  func(step string) error
	settings     *settings.Holder
	instructions InstructionFiles
	gate         *activity.Gate
	// wakes is each member's batch timer; pendingBatches are the members
	// whose batch the current write transaction changed, recomputed after it
	// commits.
	wakes                    map[string]*wakeState
	wakeLeaseTimers          map[string]LiveTimer
	wakeLeaseAfter           func(time.Duration, func()) LiveTimer
	replyDeadlineTimer       LiveTimer
	replyDeadlineAfter       LiveAfterFunc
	reportReplyDeadlineError func(error)
	pendingBatches           []string
	// pendingUnlinks are attachment files a transaction removed or deleted
	// with its rows; they are unlinked only after it commits.
	pendingUnlinks []string
	// missingAttachmentFiles counts current attachments without a file at
	// startup.
	missingAttachmentFiles int
	backupActive           bool
	deferredUnlinks        []string
}

func (r *Repository) ProjectID() string { return r.store.ProjectID() }

// Backup creates a project snapshot while keeping attachment files referenced
// by its database snapshot available until the copy is complete.
func (r *Repository) Backup(ctx context.Context, target string) (projectbackup.Result, error) {
	finish, err := r.BeginBackup()
	if err != nil {
		return projectbackup.Result{}, err
	}
	defer finish()
	projectRoot := filepath.Dir(filepath.Dir(filepath.Dir(r.store.Path())))
	return projectbackup.Create(ctx, projectRoot, r.ProjectID(), target, r.clock.Now())
}

// Settings returns a copy of the validated, currently inert project policy.
func (r *Repository) Settings() settings.Settings { return r.settings.Get() }

// SettingsHolder is the synchronized settings the room applies live.
func (r *Repository) SettingsHolder() *settings.Holder { return r.settings }

// NotifyDurableEventCommitted wakes event-stream readers after another
// repository has atomically committed a row to the shared durable event log.
func (r *Repository) NotifyDurableEventCommitted() { r.live.notifyDurable() }

// New constructs the one repository for a server process and reconciles every
// active durable session left by a prior in-memory authentication domain.
func New(ctx context.Context, store *storage.Store, sessions *session.Manager, config Config) (*Repository, error) {
	if store == nil || sessions == nil {
		return nil, errors.New("chat store and session manager are required")
	}
	holder := config.SettingsHolder
	if holder == nil {
		resolved, err := settings.Resolve(config.Settings)
		if err != nil {
			return nil, err
		}
		if holder, err = settings.NewHolder(resolved); err != nil {
			return nil, err
		}
	}
	if config.Clock == nil {
		config.Clock = systemClock{}
	}
	if config.RateClock == nil {
		config.RateClock = config.Clock
	}
	if config.Entropy == nil {
		config.Entropy = rand.Reader
	}
	config.RateLimits = normalizeRateLimits(config.RateLimits)
	if !validRateLimits(config.RateLimits) {
		return nil, errors.New("chat rate limits must be positive")
	}
	live, err := newLiveHub(config.Clock, config.Live)
	if err != nil {
		return nil, err
	}
	repository := &Repository{
		store: store, sessions: sessions, clock: config.Clock, rateClock: config.RateClock,
		entropy: config.Entropy,
		live:    live, pendingTerminals: make(map[string]session.Session),
		rates:                    newCommandRateLimiter(config.RateLimits),
		deletingChannels:         make(map[string]struct{}),
		settings:                 holder,
		instructions:             instructionFiles(config.Instructions),
		gate:                     config.Gate,
		wakes:                    make(map[string]*wakeState),
		wakeLeaseTimers:          make(map[string]LiveTimer),
		wakeLeaseAfter:           func(delay time.Duration, callback func()) LiveTimer { return time.AfterFunc(delay, callback) },
		replyDeadlineAfter:       live.config.AfterFunc,
		reportReplyDeadlineError: func(err error) { log.Printf("teamup: reply deadline scheduler: %v", err) },
	}
	if err := repository.reconcileStartup(ctx); err != nil {
		return nil, err
	}
	if repository.missingAttachmentFiles, err = repository.sweepAttachments(ctx); err != nil {
		return nil, err
	}
	if err := repository.seedLiveMembers(ctx); err != nil {
		return nil, err
	}
	repository.mu.Lock()
	repository.scheduleReplyDeadline()
	repository.mu.Unlock()
	return repository, nil
}

func normalizeRateLimits(limits RateLimits) RateLimits {
	if limits.CreateActorBurst == 0 {
		limits.CreateActorBurst = DefaultCreateActorBurst
	}
	if limits.CreateActorPerMinute == 0 {
		limits.CreateActorPerMinute = DefaultCreateActorPerMinute
	}
	if limits.CreateProjectBurst == 0 {
		limits.CreateProjectBurst = DefaultCreateProjectBurst
	}
	if limits.CreateProjectPerMinute == 0 {
		limits.CreateProjectPerMinute = DefaultCreateProjectPerMinute
	}
	if limits.CommandAgentBurst == 0 {
		limits.CommandAgentBurst = DefaultCommandAgentBurst
	}
	if limits.CommandAgentPerMinute == 0 {
		limits.CommandAgentPerMinute = DefaultCommandAgentPerMinute
	}
	if limits.CommandProjectBurst == 0 {
		limits.CommandProjectBurst = DefaultCommandProjectBurst
	}
	if limits.CommandProjectPerMinute == 0 {
		limits.CommandProjectPerMinute = DefaultCommandProjectPerMinute
	}
	return limits
}

func validRateLimits(limits RateLimits) bool {
	return limits.CreateActorBurst > 0 && limits.CreateActorPerMinute > 0 &&
		limits.CreateProjectBurst > 0 && limits.CreateProjectPerMinute > 0 &&
		limits.CommandAgentBurst > 0 && limits.CommandAgentPerMinute > 0 &&
		limits.CommandProjectBurst > 0 && limits.CommandProjectPerMinute > 0
}

func (r *Repository) now() time.Time {
	if r.inWrite {
		return r.writeNow
	}
	return r.clock.Now().UTC()
}

func (r *Repository) generateID(prefix string) (string, error) {
	id, err := identity.GenerateFrom(prefix, r.entropy)
	if err != nil {
		return "", fmt.Errorf("generate %s ID: %w", prefix, err)
	}
	return id, nil
}

func (r *Repository) withWrite(ctx context.Context, operation func(*sql.Tx) error) error {
	return r.withWriteMode(ctx, false, operation)
}

// withWriteDuringDrain is reserved for finish, terminal-session persistence,
// drain finalization, and startup reconciliation. Ordinary commands must use
// withWrite so the stopping gate is enforced at the serialization boundary.
func (r *Repository) withWriteDuringDrain(ctx context.Context, operation func(*sql.Tx) error) error {
	return r.withWriteMode(ctx, true, operation)
}

func (r *Repository) withWriteMode(ctx context.Context, allowDuringDrain bool, operation func(*sql.Tx) error) error {
	if r.inWrite {
		return errors.New("nested chat write transaction")
	}
	if (r.drainRequested.Load() || r.draining) && !allowDuringDrain {
		return ErrServerStopping
	}
	tx, err := r.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	// Freeze time only after BEGIN IMMEDIATE owns the SQLite writer lock. A
	// timestamp sampled before lock contention could authorize a lease that has
	// expired by the time this transaction is actually able to commit.
	r.inWrite = true
	r.writeNow = r.clock.Now().UTC()
	r.wroteEvent = false
	r.pendingBatches = nil
	r.pendingUnlinks = nil
	defer func() {
		r.inWrite = false
		r.writeNow = time.Time{}
		r.wroteEvent = false
	}()
	if err := operation(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit chat transaction: %w", err)
	}
	if r.wroteEvent {
		r.live.notifyDurable()
	}
	// A failed unlink leaves a file the startup sweep removes.
	if r.backupActive {
		r.deferredUnlinks = append(r.deferredUnlinks, r.pendingUnlinks...)
	} else {
		for _, path := range r.pendingUnlinks {
			os.Remove(path)
		}
	}
	r.pendingUnlinks = nil
	r.inWrite = false
	r.flushWakesLocked(ctx)
	return nil
}

// BeginBackup defers post-commit attachment unlinks without holding the
// repository mutex while the snapshot and copies run. The returned finish
// function releases every deferred unlink once and must always be called.
func (r *Repository) BeginBackup() (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.backupActive {
		return nil, projectbackup.ErrAlreadyRunning
	}
	r.backupActive = true
	finished := false
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if finished {
			return
		}
		finished = true
		r.backupActive = false
		for _, path := range r.deferredUnlinks {
			_ = os.Remove(path)
		}
		r.deferredUnlinks = nil
	}, nil
}

// BeginDrain closes the ordinary mutation gate after every mutation already
// inside repository serialization has completed. It is safe to call more than
// once and returns true only to the caller that changed the state.
func (r *Repository) BeginDrain() bool {
	first := r.drainRequested.CompareAndSwap(false, true)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.draining {
		r.draining = true
	}
	return first
}

// reserveHold admits a creator of a durable hold through the activity gate. It
// must be called before taking r.mu, and done must run after the creator's
// transaction commits or rolls back, so an idle check can never miss it.
func (r *Repository) reserveHold(ctx context.Context) (done func(), err error) {
	if r.gate == nil {
		return func() {}, nil
	}
	reservation, err := r.gate.Reserve(ctx)
	if errors.Is(err, activity.ErrDraining) {
		return nil, ErrServerStopping
	}
	if err != nil {
		return nil, err
	}
	return reservation.Done, nil
}

func (r *Repository) IsDraining() bool {
	return r.drainRequested.Load()
}

func (r *Repository) appendEvent(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
	eventType, entityType, entityID string,
	revision *int64,
	payload any,
) error {
	_, err := r.appendEventSequence(ctx, tx, actor, eventType, entityType, entityID, revision, payload)
	return err
}

// appendEventSequence is appendEvent returning the new event's sequence.
func (r *Repository) appendEventSequence(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
	eventType, entityType, entityID string,
	revision *int64,
	payload any,
) (int64, error) {
	eventID, err := r.generateID("evt")
	if err != nil {
		return 0, err
	}
	payloadJSON := []byte("{}")
	if payload != nil {
		payloadJSON, err = json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("encode event payload: %w", err)
		}
	}
	role := string(actor.Role)
	var memberID any
	var serviceID any
	if role == "" {
		role = "system"
	} else if actor.MemberID != "" {
		memberID = actor.MemberID
	}
	if role == string(session.RoleService) && actor.ServiceID != "" {
		serviceID = actor.ServiceID
	}
	sequence, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(
sequence, event_id, event_type, schema_version, committed_at_us, actor_role,
actor_member_id, actor_service_id, affected_entity_type, affected_entity_id, affected_revision,
operation, payload_json
) VALUES(?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sequence, eventID, eventType, r.now().UnixMicro(), role, memberID, serviceID,
		entityType, entityID, revision, eventType, string(payloadJSON),
	)
	if err != nil {
		return 0, fmt.Errorf("append %s event: %w", eventType, err)
	}
	r.wroteEvent = true
	return sequence, nil
}

func (r *Repository) appendActivity(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
	action, targetType, targetID string,
) error {
	activityID, err := r.generateID("act")
	if err != nil {
		return err
	}
	role := string(actor.Role)
	var memberID any
	if role == "" {
		role = "system"
	} else if actor.MemberID != "" {
		memberID = actor.MemberID
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO activity_records(
activity_id, occurred_at_us, actor_role, actor_member_id, action,
target_type, target_id, outcome, summary_json
) VALUES(?, ?, ?, ?, ?, ?, ?, 'succeeded', '{}')`,
		activityID, r.now().UnixMicro(), role, memberID, action, targetType, targetID,
	)
	if err != nil {
		return fmt.Errorf("append %s activity: %w", action, err)
	}
	return nil
}

func (r *Repository) authorizeRoomAdmin(ctx context.Context, tx *sql.Tx, actor Actor, operatorOnly bool) error {
	if actor.SessionID == "" {
		return ErrForbidden
	}
	if _, terminal := r.pendingTerminals[actor.SessionID]; terminal {
		return ErrForbidden
	}
	var role string
	var memberID sql.NullString
	var status string
	err := tx.QueryRowContext(ctx, `SELECT role, acting_member_id, status
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.SessionID, r.sessions.ServerInstanceID(), r.now().UnixMicro()).Scan(&role, &memberID, &status)
	if errors.Is(err, sql.ErrNoRows) || err == nil && status != "active" {
		return ErrForbidden
	}
	if err != nil {
		return fmt.Errorf("authorize session: %w", err)
	}
	if role != string(actor.Role) || memberID.String != actor.MemberID {
		return ErrForbidden
	}
	if actor.Role == session.RoleOperator {
		return nil
	}
	if operatorOnly || actor.Role != session.RoleAgent || actor.MemberID == "" {
		return ErrForbidden
	}
	var profile, memberStatus string
	var currentSession sql.NullString
	var epochCurrent bool
	err = tx.QueryRowContext(ctx, `SELECT a.profile, a.current_session_id, m.status,
  coalesce(m.authority_epoch = (SELECT member_epoch FROM logical_sessions WHERE session_id = ?), 0)
FROM agent_members a JOIN members m ON m.member_id = a.member_id
WHERE a.member_id = ?`, actor.SessionID, actor.MemberID).Scan(&profile, &currentSession, &memberStatus, &epochCurrent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return fmt.Errorf("authorize coordinator: %w", err)
	}
	if profile != string(ProfileCoordinator) || memberStatus != string(MemberActive) || currentSession.String != actor.SessionID {
		return ErrForbidden
	}
	if !epochCurrent {
		return ErrMemberDismissed
	}
	return nil
}

func (r *Repository) reconcileStartup(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withWriteDuringDrain(ctx, func(tx *sql.Tx) error {
		now := r.now().UnixMicro()
		rows, err := tx.QueryContext(ctx, `SELECT session_id, role, acting_member_id
FROM logical_sessions WHERE status = 'active' ORDER BY session_id`)
		if err != nil {
			return fmt.Errorf("list stale sessions: %w", err)
		}
		type staleSession struct {
			id, role string
			memberID sql.NullString
		}
		var stale []staleSession
		for rows.Next() {
			var item staleSession
			if err := rows.Scan(&item.id, &item.role, &item.memberID); err != nil {
				rows.Close()
				return fmt.Errorf("scan stale session: %w", err)
			}
			stale = append(stale, item)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close stale session rows: %w", err)
		}
		for _, item := range stale {
			if item.role == "agent" && item.memberID.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE agent_members SET current_session_id = NULL
WHERE member_id = ? AND current_session_id = ?`, item.memberID.String, item.id); err != nil {
					return fmt.Errorf("clear stale session fence: %w", err)
				}
			}
			if item.memberID.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE members SET
last_online_at_us = max(?, created_at_us, coalesce(last_online_at_us, 0))
WHERE member_id = ?`, now, item.memberID.String); err != nil {
					return fmt.Errorf("record stale offline presence: %w", err)
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE logical_sessions SET
status = 'revoked', closed_at_us = max(?, last_renewed_at_us), close_code = 'server_restart'
WHERE session_id = ? AND status = 'active'`, now, item.id); err != nil {
				return fmt.Errorf("revoke stale session: %w", err)
			}
		}
		return r.reconcileReplyDeadlinesTx(ctx, tx)
	})
	if err != nil {
		return err
	}
	return nil
}

func instructionFiles(files InstructionFiles) InstructionFiles {
	if files == nil {
		return newMemoryInstructions()
	}
	return files
}

// SetAllowDismissedRejoin applies the allow_dismissed_rejoin setting; the next
// join decision uses it. Members already admitted are never affected.
func (r *Repository) SetAllowDismissedRejoin(allowed bool) { r.allowDismissedRejoin.Store(allowed) }

// AppendConfigChanged records config.changed as durable room events in one
// transaction: the room-wide event, and one event addressed to each service in
// targets (the services whose own sections changed). It never starts a model
// turn: no entry or wake is created.
func (r *Repository) AppendConfigChanged(ctx context.Context, revision string, sections, targets []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	payload := map[string]any{"revision": revision, "sections": sections}
	return r.withWrite(ctx, func(tx *sql.Tx) error {
		if err := r.appendEvent(ctx, tx, Actor{}, "config.changed", "room", r.store.ProjectID(), nil, payload); err != nil {
			return err
		}
		for _, target := range targets {
			if identity.Validate(target, "svc") != nil {
				return fmt.Errorf("%w: config.changed target %q is not a service ID", ErrInvalidRequest, target)
			}
			sequence, err := r.appendEventSequence(ctx, tx, Actor{}, "config.changed", "room", r.store.ProjectID(), nil, payload)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE durable_events SET target_service_id=? WHERE sequence=?", target, sequence); err != nil {
				return fmt.Errorf("address config.changed: %w", err)
			}
		}
		return nil
	})
}
