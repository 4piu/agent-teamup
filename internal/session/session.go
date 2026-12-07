// Package session manages process-local logical sessions and bearer handles.
package session

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
)

const (
	AuthorizationScheme = "TeamupSession"

	DefaultLeaseDuration           = 90 * time.Second
	DefaultHeartbeatRecommendation = 30 * time.Second
	DefaultReapInterval            = 10 * time.Second

	handleBytes = 32
	handleChars = 43
)

var (
	ErrInvalidAuthorization = errors.New("invalid Teamup authorization")
	ErrUnauthenticated      = errors.New("session is not authenticated")
	ErrSessionClosed        = errors.New("session is closed")
	ErrSessionRevoked       = errors.New("session is revoked")
	ErrSessionExpired       = errors.New("session is expired")
	ErrSessionReplaced      = errors.New("session was replaced")
)

type Role string

const (
	RoleOperator Role = "operator"
	RoleAgent    Role = "agent"
	RoleService  Role = "service"
)

type Status string

const (
	StatusActive   Status = "active"
	StatusClosed   Status = "closed"
	StatusRevoked  Status = "revoked"
	StatusExpired  Status = "expired"
	StatusReplaced Status = "replaced"
)

// Clock permits deterministic lease tests without changing process time.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Config selects local lease mechanics. Zero fields use the package defaults.
type Config struct {
	LeaseDuration           time.Duration
	HeartbeatRecommendation time.Duration
	ReapInterval            time.Duration
	Clock                   Clock
	Entropy                 io.Reader
}

// Credential is a session handle as a caller presents it. The handle is the
// session's identifier on the wire; Manager resolves it to the session.
type Credential string

// HumanKey is the room-owned identity of one human browser tab.
type HumanKey struct{ Member, Client, Tab string }

// Session is a snapshot of logical session state.
type Session struct {
	HumanKey         *HumanKey
	ID               string
	ConnectionID     string
	ServerInstanceID string
	Role             Role
	ActingMemberID   string
	ActingServiceID  string
	Status           Status
	IssuedAt         time.Time
	LastRenewedAt    time.Time
	ExpiresAt        time.Time
	ClosedAt         time.Time
	MemberEpoch      int64
}

// Issued is returned by Issue. It is the only result that carries the
// handle; lookups resolve a handle to its Session.
type Issued struct {
	Session Session
	Handle  Credential
}

type IssueRequest struct {
	HumanKey        *HumanKey
	Role            Role
	ActingMemberID  string
	ActingServiceID string
	// MemberEpoch is the acting member's authority epoch when an agent
	// session is issued. It is recorded only; nothing authorizes against it
	// until expiry handling is implemented.
	MemberEpoch int64
}

type record struct {
	session Session
}

// Manager is bound to one server process instance. Constructing a new Manager
// creates an empty authentication domain, even with the same project data.
type Manager struct {
	mu                      sync.Mutex
	serverInstanceID        string
	leaseDuration           time.Duration
	heartbeatRecommendation time.Duration
	reapInterval            time.Duration
	clock                   Clock
	entropy                 io.Reader
	byHandle                map[Credential]*record
	byID                    map[string]Credential
	byHumanKey              map[HumanKey]string
	current                 map[string]string
}

func NewManager(serverInstanceID string, config Config) (*Manager, error) {
	if strings.TrimSpace(serverInstanceID) == "" {
		return nil, errors.New("server instance ID is required")
	}
	if config.LeaseDuration == 0 {
		config.LeaseDuration = DefaultLeaseDuration
	}
	if config.HeartbeatRecommendation == 0 {
		config.HeartbeatRecommendation = DefaultHeartbeatRecommendation
	}
	if config.ReapInterval == 0 {
		config.ReapInterval = DefaultReapInterval
	}
	if config.Clock == nil {
		config.Clock = systemClock{}
	}
	if config.Entropy == nil {
		config.Entropy = rand.Reader
	}
	if config.LeaseDuration <= 0 {
		return nil, errors.New("lease duration must be positive")
	}
	if config.HeartbeatRecommendation <= 0 || config.HeartbeatRecommendation >= config.LeaseDuration {
		return nil, errors.New("heartbeat recommendation must be positive and shorter than the lease")
	}
	if config.ReapInterval <= 0 {
		return nil, errors.New("reap interval must be positive")
	}
	return &Manager{
		serverInstanceID:        serverInstanceID,
		leaseDuration:           config.LeaseDuration,
		heartbeatRecommendation: config.HeartbeatRecommendation,
		reapInterval:            config.ReapInterval,
		clock:                   config.Clock,
		entropy:                 config.Entropy,
		byHandle:                make(map[Credential]*record),
		byID:                    make(map[string]Credential),
		byHumanKey:              make(map[HumanKey]string),
		current:                 make(map[string]string),
	}, nil
}

func (m *Manager) ServerInstanceID() string { return m.serverInstanceID }

func (m *Manager) LeaseDuration() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.leaseDuration
}

func (m *Manager) HeartbeatRecommendation() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.heartbeatRecommendation
}

func (m *Manager) ReapInterval() time.Duration { return m.reapInterval }

// SetConnectionTimeout applies the room's live connection policy. Existing
// active sessions keep their last-renewed instant and receive the new deadline.
func (m *Manager) SetConnectionTimeout(timeout time.Duration) error {
	if timeout < 10*time.Second || timeout > 10*time.Minute {
		return errors.New("connection timeout is outside the supported bound")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leaseDuration = timeout
	m.heartbeatRecommendation = timeout / 3
	for _, rec := range m.byHandle {
		if rec.session.Status == StatusActive {
			rec.session.ExpiresAt = rec.session.LastRenewedAt.Add(timeout)
		}
	}
	return nil
}

// Snapshots returns process-local state without renewing or
// otherwise transitioning leases. Callers must still compare ExpiresAt with
// their current clock and validate any durable authorization fence.
func (m *Manager) Snapshots() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]Session, 0, len(m.byHandle))
	for _, rec := range m.byHandle {
		result = append(result, rec.session)
	}
	return result
}

func (m *Manager) Issue(request IssueRequest) (Issued, error) {
	if request.HumanKey != nil && (request.Role != RoleOperator || request.HumanKey.Member != request.ActingMemberID || request.HumanKey.Client == "" || request.HumanKey.Tab == "") {
		return Issued{}, errors.New("human key requires an operator and its member, client and tab")
	}

	switch request.Role {
	case RoleOperator:
		if request.ActingServiceID != "" {
			return Issued{}, errors.New("operator session cannot act as a service")
		}
	case RoleAgent:
		if request.ActingServiceID != "" {
			return Issued{}, errors.New("agent session cannot act as a service")
		}
	case RoleService:
		if request.ActingMemberID != "" {
			return Issued{}, errors.New("service session cannot act as a member")
		}
		if err := identity.Validate(request.ActingServiceID, "svc"); err != nil {
			return Issued{}, errors.New("acting service ID must be a valid svc ID")
		}
	default:
		return Issued{}, errors.New("session role must be operator, agent, or service")
	}
	if (request.Role == RoleAgent) != (request.MemberEpoch >= 1) || request.MemberEpoch < 0 {
		return Issued{}, errors.New("an agent session, and only an agent session, records a member epoch of at least 1")
	}
	if request.Role == RoleAgent || request.ActingMemberID != "" {
		if err := identity.Validate(request.ActingMemberID, "mem"); err != nil {
			return Issued{}, errors.New("acting member ID must be a valid mem ID")
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for attempts := 0; attempts < 16; attempts++ {
		raw := make([]byte, handleBytes)
		if _, err := io.ReadFull(m.entropy, raw); err != nil {
			return Issued{}, fmt.Errorf("generate session handle: %w", err)
		}
		handle := Credential(base64.RawURLEncoding.EncodeToString(raw))
		if _, exists := m.byHandle[handle]; exists {
			continue
		}
		id, err := identity.GenerateFrom("ses", m.entropy)
		if err != nil {
			return Issued{}, fmt.Errorf("generate session ID: %w", err)
		}
		if _, exists := m.byID[id]; exists {
			continue
		}
		connectionRaw := make([]byte, 16)
		if _, err := io.ReadFull(m.entropy, connectionRaw); err != nil {
			return Issued{}, fmt.Errorf("generate connection ID: %w", err)
		}
		now := m.clock.Now().UTC()
		snapshot := Session{
			ID:               id,
			HumanKey:         cloneHumanKey(request.HumanKey),
			ConnectionID:     hex.EncodeToString(connectionRaw),
			ServerInstanceID: m.serverInstanceID,
			Role:             request.Role,
			ActingMemberID:   request.ActingMemberID,
			ActingServiceID:  request.ActingServiceID,
			Status:           StatusActive,
			IssuedAt:         now,
			LastRenewedAt:    now,
			ExpiresAt:        now.Add(m.leaseDuration),
			MemberEpoch:      request.MemberEpoch,
		}
		m.byHandle[handle] = &record{session: snapshot}
		m.byID[id] = handle
		return Issued{Session: snapshot, Handle: handle}, nil
	}
	return Issued{}, errors.New("could not generate a unique logical session")
}

// Authenticate validates and renews a successful non-stream request.
func (m *Manager) Authenticate(credential Credential) (Session, error) {
	return m.lookup(credential, true)
}

// Heartbeat explicitly validates and renews the session lease.
func (m *Manager) Heartbeat(credential Credential) (Session, error) {
	return m.lookup(credential, true)
}

// Lookup validates without renewal and is suitable for SSE establishment.
func (m *Manager) Lookup(credential Credential) (Session, error) {
	return m.lookup(credential, false)
}

// Peek classifies a live in-memory handle without renewal or expiry mutation.
func (m *Manager) Peek(credential Credential) (Role, bool) {
	if validateHandle(credential) != nil {
		return "", false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byHandle[credential]
	if !ok || rec.session.Status != StatusActive || !m.clock.Now().Before(rec.session.ExpiresAt) {
		return "", false
	}
	return rec.session.Role, true
}

func (m *Manager) lookup(credential Credential, renew bool) (Session, error) {
	if err := validateHandle(credential); err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byHandle[credential]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	now := m.clock.Now().UTC()
	if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
		m.terminalize(&rec.session, StatusExpired, now)
	}
	if err := statusError(rec.session.Status); err != nil {
		return rec.session, err
	}
	if renew {
		if now.Before(rec.session.LastRenewedAt) {
			now = rec.session.LastRenewedAt
		}
		rec.session.LastRenewedAt = now
		rec.session.ExpiresAt = now.Add(m.leaseDuration)
	}
	return rec.session, nil
}

func (m *Manager) Close(credential Credential) (Session, error) {
	return m.transition(credential, StatusClosed)
}

func (m *Manager) Revoke(credential Credential) (Session, error) {
	return m.transition(credential, StatusRevoked)
}

// RevokeID revokes a known session by its ID. It is used after an authorized durable operation such as
// member detach or dismissal has selected the current session ID.
func (m *Manager) RevokeID(sessionID string) (Session, error) {
	if err := identity.Validate(sessionID, "ses"); err != nil {
		return Session{}, ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	handle, ok := m.byID[sessionID]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	return m.transitionRecord(m.byHandle[handle], StatusRevoked), nil
}

// ReplaceID terminalizes a known active handle because a newer connection
// with the same client key took ownership.
func (m *Manager) ReplaceID(sessionID string) (Session, error) {
	if err := identity.Validate(sessionID, "ses"); err != nil {
		return Session{}, ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	handle, ok := m.byID[sessionID]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	return m.transitionRecord(m.byHandle[handle], StatusReplaced), nil
}

func (m *Manager) Expire(credential Credential) (Session, error) {
	return m.transition(credential, StatusExpired)
}

func (m *Manager) transition(credential Credential, target Status) (Session, error) {
	if err := validateHandle(credential); err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byHandle[credential]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	return m.transitionRecord(rec, target), nil
}

func (m *Manager) transitionRecord(rec *record, target Status) Session {
	now := m.clock.Now().UTC()
	if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
		m.terminalize(&rec.session, StatusExpired, now)
	}
	if rec.session.Status == StatusActive {
		m.terminalize(&rec.session, target, now)
	}
	return rec.session
}

// ReapExpired atomically marks all leases at or beyond their deadline. The
// runtime owner calls it at ReapInterval; the manager owns no goroutine.
func (m *Manager) ReapExpired() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now().UTC()
	var expired []Session
	for _, rec := range m.byHandle {
		if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
			m.terminalize(&rec.session, StatusExpired, now)
			expired = append(expired, rec.session)
		}
	}
	return expired
}

func (m *Manager) terminalize(session *Session, status Status, now time.Time) {
	if m.current[session.ActingMemberID] == session.ID {
		delete(m.current, session.ActingMemberID)
	}
	if now.Before(session.LastRenewedAt) {
		now = session.LastRenewedAt
	}
	session.Status = status
	session.ClosedAt = now
}

func statusError(status Status) error {
	switch status {
	case StatusActive:
		return nil
	case StatusClosed:
		return ErrSessionClosed
	case StatusRevoked:
		return ErrSessionRevoked
	case StatusExpired:
		return ErrSessionExpired
	case StatusReplaced:
		return ErrSessionReplaced
	default:
		return ErrUnauthenticated
	}
}

func validateHandle(handle Credential) error {
	if len(handle) != handleChars {
		return ErrInvalidAuthorization
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(string(handle))
	if err != nil || len(raw) != handleBytes {
		return ErrInvalidAuthorization
	}
	return nil
}

// ParseAuthorizationValues accepts exactly one Authorization field value in
// the canonical "TeamupSession <handle>" form.
func ParseAuthorizationValues(values []string) (Credential, error) {
	if len(values) != 1 {
		return "", ErrInvalidAuthorization
	}
	value := values[0]
	prefix := AuthorizationScheme + " "
	if !strings.HasPrefix(value, prefix) || len(value) != len(prefix)+handleChars {
		return "", ErrInvalidAuthorization
	}
	handle := Credential(value[len(prefix):])
	if err := validateHandle(handle); err != nil {
		return "", ErrInvalidAuthorization
	}
	return handle, nil
}

// ParseAuthorizationHeader counts field values case-insensitively so multiple
// map keys cannot bypass duplicate-header rejection.
func ParseAuthorizationHeader(header http.Header) (Credential, error) {
	var values []string
	for name, candidates := range header {
		if strings.EqualFold(name, "Authorization") {
			values = append(values, candidates...)
		}
	}
	return ParseAuthorizationValues(values)
}

func cloneHumanKey(key *HumanKey) *HumanKey {
	if key == nil {
		return nil
	}
	copy := *key
	return &copy
}

// CurrentHumanSession is read under the repository's admission lock; publication
// of the successor index is separate from Issue so a failed durable write cannot
// evict its predecessor.
func (m *Manager) CurrentHumanSession(key HumanKey) (Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	handle, ok := m.byID[m.byHumanKey[key]]
	if !ok {
		return Session{}, false
	}
	rec := m.byHandle[handle]
	if rec.session.Status != StatusActive {
		return Session{}, false
	}
	return rec.session, true
}
func (m *Manager) IndexHumanSession(key HumanKey, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if handle, ok := m.byID[id]; ok {
		rec := m.byHandle[handle]
		if rec.session.Status == StatusActive && rec.session.HumanKey != nil && *rec.session.HumanKey == key {
			m.byHumanKey[key] = id
		}
	}
}
func (m *Manager) PurgeEnded() {
	m.mu.Lock()
	defer m.mu.Unlock()
	cutoff := m.clock.Now().UTC().Add(-m.leaseDuration)
	for handle, rec := range m.byHandle {
		s := rec.session
		if s.Status == StatusActive || s.ClosedAt.After(cutoff) {
			continue
		}
		delete(m.byHandle, handle)
		delete(m.byID, s.ID)
		if s.HumanKey != nil && m.byHumanKey[*s.HumanKey] == s.ID {
			delete(m.byHumanKey, *s.HumanKey)
		}
	}
}

// Active reads a session without renewing it or changing its lease.
func (m *Manager) Active(id string, now time.Time) (Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	handle, ok := m.byID[id]
	if !ok {
		return Session{}, false
	}
	s := m.byHandle[handle].session
	return s, s.Status == StatusActive && s.ServerInstanceID == m.serverInstanceID && now.Before(s.ExpiresAt)
}

// ClaimAgent publishes the current agent only after the issuing transaction commits.
func (m *Manager) ClaimAgent(memberID, sessionID, replacedID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.current[memberID]
	if current != "" && (replacedID == "" || current != replacedID) {
		return false
	}
	m.current[memberID] = sessionID
	return true
}
func (m *Manager) CurrentAgent(memberID string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current[memberID]
}
func (m *Manager) ForMember(memberID string) []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	var result []Session
	for _, rec := range m.byHandle {
		if rec.session.ActingMemberID == memberID && rec.session.Status == StatusActive {
			result = append(result, rec.session)
		}
	}
	return result
}
