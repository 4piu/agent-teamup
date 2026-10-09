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
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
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
	limits                     Limits
	live                       *liveHub
	mu                         sync.Mutex
	writeNow                   time.Time
	inWrite                    bool
	wroteEvent                 bool
	pendingTerminals           map[string]session.Session
	deliveryListAfterWatermark func()
	rates                      *commandRateLimiter
	drainRequested             atomic.Bool
	draining                   bool
	executionChanged           chan struct{}
	deletingChannels           map[string]struct{}
	sendWaitTimeout            time.Duration
	messageReadAfterEnvelope   func()
	// cutoffFault fails the dismissal cutoff after a named step; tests only.
	cutoffFault func(step string) error
	settings    settings.Settings
	gate        *activity.Gate
}

func (r *Repository) ProjectID() string              { return r.store.ProjectID() }
func (r *Repository) SendWaitTimeout() time.Duration { return r.sendWaitTimeout }

// Settings returns a copy of the validated, currently inert project policy.
func (r *Repository) Settings() settings.Settings { return r.settings }

// NotifyDurableEventCommitted wakes event-stream readers after another
// repository has atomically committed a row to the shared durable event log.
func (r *Repository) NotifyDurableEventCommitted() { r.live.notifyDurable() }

// New constructs the one repository for a server process and reconciles every
// active durable session left by a prior in-memory authentication domain.
func New(ctx context.Context, store *storage.Store, sessions *session.Manager, config Config) (*Repository, error) {
	if store == nil || sessions == nil {
		return nil, errors.New("chat store and session manager are required")
	}
	selected, err := settings.Resolve(config.Settings)
	if err != nil {
		return nil, err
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
	if config.SendWaitTimeout == 0 {
		config.SendWaitTimeout = 20 * time.Second
	}
	if config.SendWaitTimeout < 0 {
		return nil, errors.New("send wait timeout must be positive")
	}
	config.Limits = normalizeLimits(config.Limits)
	config.RateLimits = normalizeRateLimits(config.RateLimits)
	if config.Limits.MaxPendingDeliveriesPerRecipient < 1 || config.Limits.MaxPendingDeliveriesPerProject < 1 ||
		config.Limits.MaxExecutingDeliveriesPerRecipient < 1 || config.Limits.MaxExecutingDeliveriesPerProject < 1 ||
		config.Limits.MaxDeliveriesPerChain < 1 {
		return nil, errors.New("chat resource limits must be positive")
	}
	if config.Limits.MaxDeliveriesPerChain > maxConfigurableDeliveriesPerChain {
		return nil, fmt.Errorf("maximum deliveries per chain cannot exceed %d", maxConfigurableDeliveriesPerChain)
	}
	if !validRateLimits(config.RateLimits) {
		return nil, errors.New("chat rate limits must be positive")
	}
	live, err := newLiveHub(config.Clock, config.Live)
	if err != nil {
		return nil, err
	}
	repository := &Repository{
		store: store, sessions: sessions, clock: config.Clock, rateClock: config.RateClock,
		entropy: config.Entropy, limits: config.Limits,
		live: live, pendingTerminals: make(map[string]session.Session),
		rates:            newCommandRateLimiter(config.RateLimits),
		executionChanged: make(chan struct{}, 1),
		deletingChannels: make(map[string]struct{}),
		sendWaitTimeout:  config.SendWaitTimeout,
		settings:         selected,
		gate:             config.Gate,
	}
	if err := repository.reconcileStartup(ctx); err != nil {
		return nil, err
	}
	if err := repository.seedLiveMembers(ctx); err != nil {
		return nil, err
	}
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

func normalizeLimits(limits Limits) Limits {
	if limits.MaxPendingDeliveriesPerRecipient == 0 {
		limits.MaxPendingDeliveriesPerRecipient = DefaultMaxPendingDeliveriesPerRecipient
	}
	if limits.MaxPendingDeliveriesPerProject == 0 {
		limits.MaxPendingDeliveriesPerProject = DefaultMaxPendingDeliveriesPerProject
	}
	if limits.MaxExecutingDeliveriesPerRecipient == 0 {
		limits.MaxExecutingDeliveriesPerRecipient = DefaultMaxExecutingDeliveriesPerRecipient
	}
	if limits.MaxExecutingDeliveriesPerProject == 0 {
		limits.MaxExecutingDeliveriesPerProject = DefaultMaxExecutingDeliveriesPerProject
	}
	if limits.MaxDeliveriesPerChain == 0 {
		limits.MaxDeliveriesPerChain = DefaultMaxDeliveriesPerChain
	}
	return limits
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
	r.notifyExecutionChanged()
	return nil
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
		r.notifyExecutionChanged()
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

func (r *Repository) notifyExecutionChanged() {
	select {
	case r.executionChanged <- struct{}{}:
	default:
	}
}

// ExecutingDeliveryCount is the durable authority used by the runtime drain.
// Once BeginDrain succeeds the count is monotonic because new starts are gated.
func (r *Repository) ExecutingDeliveryCount(ctx context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var count int
	if err := r.store.DB().QueryRowContext(ctx,
		"SELECT count(*) FROM deliveries WHERE state = 'executing'",
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count executing deliveries: %w", err)
	}
	return count, nil
}

// WaitForNoExecuting waits on a coalesced hint and re-queries durable state on
// every wake. Context expiry leaves final transition policy to ShutdownSessions.
func (r *Repository) WaitForNoExecuting(ctx context.Context) error {
	for {
		count, err := r.ExecutingDeliveryCount(ctx)
		if err != nil {
			return err
		}
		if count == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.executionChanged:
		}
	}
}

func (r *Repository) appendEvent(
	ctx context.Context,
	tx *sql.Tx,
	actor Actor,
	eventType, entityType, entityID string,
	revision *int64,
	payload any,
) error {
	eventID, err := r.generateID("evt")
	if err != nil {
		return err
	}
	payloadJSON := []byte("{}")
	if payload != nil {
		payloadJSON, err = json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode event payload: %w", err)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(
event_id, event_type, schema_version, committed_at_us, actor_role,
actor_member_id, actor_service_id, affected_entity_type, affected_entity_id, affected_revision,
operation, payload_json
) VALUES(?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		eventID, eventType, r.now().UnixMicro(), role, memberID, serviceID,
		entityType, entityID, revision, eventType, string(payloadJSON),
	)
	if err != nil {
		return fmt.Errorf("append %s event: %w", eventType, err)
	}
	r.wroteEvent = true
	return nil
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
		_, err = r.resolveExecutingDeliveriesQuery(ctx, tx, now, "server_restart", Actor{},
			`SELECT d.delivery_id, d.revision FROM deliveries d
JOIN logical_sessions s ON s.session_id = d.executing_session_id
WHERE d.state = 'executing' AND s.status = 'active' ORDER BY d.delivery_id`)
		if err != nil {
			return err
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
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}
