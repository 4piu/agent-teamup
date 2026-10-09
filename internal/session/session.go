// Package session manages process-local logical sessions and bearer handles.
package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
)

type Role string

const (
	RoleOperator Role = "operator"
	RoleAgent    Role = "agent"
	RoleService  Role = "service"
)

type Status string

const (
	StatusActive  Status = "active"
	StatusClosed  Status = "closed"
	StatusRevoked Status = "revoked"
	StatusExpired Status = "expired"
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

// Credential wraps the bearer secret so ordinary formatting cannot disclose
// it. Value is intended only for the one bootstrap response or Authorization
// header construction.
type Credential struct {
	value string
}

func (c Credential) Value() string { return c.value }

func (Credential) String() string { return "<redacted Teamup session>" }

func (Credential) GoString() string { return "session.Credential{<redacted>}" }

// Session is a secret-free snapshot of logical session state.
type Session struct {
	ID               string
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

// Issued is returned exactly once by Issue. Manager state retains no Handle
// plaintext, and no later lookup returns it.
type Issued struct {
	Session Session
	Handle  Credential
}

func (i Issued) String() string {
	return fmt.Sprintf("session.Issued{Session:%s, Handle:<redacted>}", i.Session.ID)
}

func (i Issued) GoString() string { return i.String() }

type IssueRequest struct {
	Role            Role
	ActingMemberID  string
	ActingServiceID string
	// MemberEpoch is the acting member's authority epoch when an agent
	// session is issued. It is recorded only; nothing authorizes against it
	// until P1.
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
	byDigest                map[[sha256.Size]byte]*record
	byID                    map[string][sha256.Size]byte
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
		byDigest:                make(map[[sha256.Size]byte]*record),
		byID:                    make(map[string][sha256.Size]byte),
	}, nil
}

func (m *Manager) ServerInstanceID() string { return m.serverInstanceID }

func (m *Manager) LeaseDuration() time.Duration { return m.leaseDuration }

func (m *Manager) HeartbeatRecommendation() time.Duration {
	return m.heartbeatRecommendation
}

func (m *Manager) ReapInterval() time.Duration { return m.reapInterval }

// Snapshots returns secret-free process-local state without renewing or
// otherwise transitioning leases. Callers must still compare ExpiresAt with
// their current clock and validate any durable authorization fence.
func (m *Manager) Snapshots() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := make([]Session, 0, len(m.byDigest))
	for _, rec := range m.byDigest {
		result = append(result, rec.session)
	}
	return result
}

func (m *Manager) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("session.Manager{server_instance:%q, sessions:%d}", m.serverInstanceID, len(m.byDigest))
}

func (m *Manager) GoString() string { return m.String() }

func (m *Manager) Issue(request IssueRequest) (Issued, error) {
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
		handle := base64.RawURLEncoding.EncodeToString(raw)
		digest := sha256.Sum256([]byte(handle))
		if _, exists := m.byDigest[digest]; exists {
			continue
		}
		id, err := identity.GenerateFrom("ses", m.entropy)
		if err != nil {
			return Issued{}, fmt.Errorf("generate session ID: %w", err)
		}
		if _, exists := m.byID[id]; exists {
			continue
		}
		now := m.clock.Now().UTC()
		snapshot := Session{
			ID:               id,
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
		m.byDigest[digest] = &record{session: snapshot}
		m.byID[id] = digest
		return Issued{Session: snapshot, Handle: Credential{value: handle}}, nil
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

func (m *Manager) lookup(credential Credential, renew bool) (Session, error) {
	digest, err := credentialDigest(credential)
	if err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byDigest[digest]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	now := m.clock.Now().UTC()
	if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
		terminalize(&rec.session, StatusExpired, now)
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

// RevokeID revokes a known internal session without recovering or retaining
// its bearer handle. It is used after an authorized durable operation such as
// member detach or dismissal has selected the current session ID.
func (m *Manager) RevokeID(sessionID string) (Session, error) {
	if err := identity.Validate(sessionID, "ses"); err != nil {
		return Session{}, ErrUnauthenticated
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	digest, ok := m.byID[sessionID]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	return m.transitionRecord(m.byDigest[digest], StatusRevoked), nil
}

func (m *Manager) Expire(credential Credential) (Session, error) {
	return m.transition(credential, StatusExpired)
}

func (m *Manager) transition(credential Credential, target Status) (Session, error) {
	digest, err := credentialDigest(credential)
	if err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.byDigest[digest]
	if !ok {
		return Session{}, ErrUnauthenticated
	}
	return m.transitionRecord(rec, target), nil
}

func (m *Manager) transitionRecord(rec *record, target Status) Session {
	now := m.clock.Now().UTC()
	if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
		terminalize(&rec.session, StatusExpired, now)
	}
	if rec.session.Status == StatusActive {
		terminalize(&rec.session, target, now)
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
	for _, rec := range m.byDigest {
		if rec.session.Status == StatusActive && !now.Before(rec.session.ExpiresAt) {
			terminalize(&rec.session, StatusExpired, now)
			expired = append(expired, rec.session)
		}
	}
	return expired
}

func terminalize(session *Session, status Status, now time.Time) {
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
	default:
		return ErrUnauthenticated
	}
}

func credentialDigest(credential Credential) ([sha256.Size]byte, error) {
	if err := validateHandle(credential.value); err != nil {
		return [sha256.Size]byte{}, ErrInvalidAuthorization
	}
	return sha256.Sum256([]byte(credential.value)), nil
}

func validateHandle(handle string) error {
	if len(handle) != handleChars {
		return ErrInvalidAuthorization
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(handle)
	if err != nil || len(raw) != handleBytes {
		return ErrInvalidAuthorization
	}
	return nil
}

// ParseAuthorizationValues accepts exactly one Authorization field value in
// the canonical "TeamupSession <handle>" form.
func ParseAuthorizationValues(values []string) (Credential, error) {
	if len(values) != 1 {
		return Credential{}, ErrInvalidAuthorization
	}
	value := values[0]
	prefix := AuthorizationScheme + " "
	if !strings.HasPrefix(value, prefix) || len(value) != len(prefix)+handleChars {
		return Credential{}, ErrInvalidAuthorization
	}
	handle := value[len(prefix):]
	if err := validateHandle(handle); err != nil {
		return Credential{}, ErrInvalidAuthorization
	}
	return Credential{value: handle}, nil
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
