package plugins

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/internal/activity"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

var (
	ErrEnablementNotFound          = errors.New("plugin enablement was not found")
	ErrEnablementRevisionConflict  = errors.New("plugin enablement revision conflict")
	ErrEnablementForbidden         = errors.New("plugin enablement mutation is forbidden")
	ErrEnablementDraining          = errors.New("plugin enablement repository is draining")
	ErrEnablementComponentConflict = errors.New("plugin component kind conflicts with its project tombstone")
	ErrEnablementInvalidRequest    = errors.New("invalid plugin enablement request")
)

const MaxProjectEnablements = 256

// ProjectRepositoryConfig supplies deterministic dependencies for tests. Zero
// fields select cryptographic entropy and the process wall clock.
type ProjectRepositoryConfig struct {
	Now                     func() time.Time
	Entropy                 io.Reader
	OnDurableEventCommitted func()
	ServiceSessionManager   *session.Manager
	// Settings is copied and stored inertly. Nil selects project defaults.
	Settings *settings.Settings
	// SettingsHolder, when set, is shared with the room so a reload applies live.
	SettingsHolder *settings.Holder
	// Gate admits hold creators (command claims and work holds). Nil admits
	// everything, for tests that build the repository alone.
	Gate *activity.Gate
	// AgentsAfterServerRestart reads the project setting. It classifies
	// sessions a lost server left open, at construction, and is captured into
	// each issued session. Nil selects the default.
	AgentsAfterServerRestart func() (AgentsAfterServerRestart, error)
	// OnSettingFailure receives a setting read failure that was resolved to a
	// counted stop. Nil discards it.
	OnSettingFailure func(error)
	// PluginConfig returns the current configuration revision and the
	// sections one plugin uses. Nil offers none.
	PluginConfig func(pluginID string) PluginConfig
}

// EnableRequest is the complete owner-selected project configuration. Revision
// zero creates a first enablement; later writes must name the current revision.
type EnableRequest struct {
	ExpectedRevision int64
	ConfigPath       string
}

// EnablementResult distinguishes a durable transition from a direct idempotent
// replay. Unchanged operations do not append duplicate activity records.
type EnablementResult struct {
	Enablement   Enablement
	Changed      bool
	StartFailure string
}

// ProjectRepository owns SQLite-authoritative project plugin enablement. Its
// write mutex is also the drain boundary: after BeginDrain returns, no plugin
// enablement transaction can commit.
type ProjectRepository struct {
	store                   *storage.Store
	registry                *Registry
	serverInstanceID        string
	now                     func() time.Time
	entropy                 io.Reader
	onDurableEventCommitted func()
	serviceSessions         *session.Manager
	serviceTerminals        map[string]struct{}
	serviceTerminalCodes    map[string]string
	// servicePins belongs to this server instance, not project policy. A pin is
	// the bundle last launched: the first validated activation sets it, a
	// requested launch replaces it, and it survives stop/disable.
	servicePins map[string]servicePin
	// serviceLaunches records each issued session's launch purpose and the
	// setting captured with it, for that session's service context.
	serviceLaunches          map[string]launchRecord
	agentsAfterServerRestart func() (AgentsAfterServerRestart, error)
	onSettingFailure         func(error)
	pluginConfig             func(pluginID string) PluginConfig
	// admissionMu serializes a complete agent authorization+session creation
	// against enablement commits. The order is admissionMu, registry lock,
	// repository.mu, then SQLite; never acquire admissionMu while holding any
	// of the latter locks.
	admissionMu sync.Mutex

	mu       sync.Mutex
	draining bool
	settings *settings.Holder
	gate     *activity.Gate
}

// CaptureShutdownChoice reads agents_after_server_restart once, when the
// server's shutdown begins. A failure is reported and resolves to off, so
// the stop is counted.
func (repository *ProjectRepository) CaptureShutdownChoice() AgentsAfterServerRestart {
	choice, err := ShutdownChoice(repository.agentsAfterServerRestart)
	if err != nil && repository.onSettingFailure != nil {
		repository.onSettingFailure(err)
	}
	return choice
}

// Settings returns a copy of the validated, currently inert project policy.
func (repository *ProjectRepository) Settings() settings.Settings { return repository.settings.Get() }

func NewProjectRepository(
	store *storage.Store,
	registry *Registry,
	serverInstanceID string,
	config ProjectRepositoryConfig,
) (*ProjectRepository, error) {
	if store == nil || registry == nil {
		return nil, errors.New("plugin project store and user registry are required")
	}
	if serverInstanceID == "" {
		return nil, errors.New("plugin project server instance ID is required")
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
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Entropy == nil {
		config.Entropy = rand.Reader
	}
	if config.ServiceSessionManager == nil {
		var err error
		config.ServiceSessionManager, err = session.NewManager(serverInstanceID, session.Config{})
		if err != nil {
			return nil, fmt.Errorf("create plugin service-session manager: %w", err)
		}
	}
	if config.ServiceSessionManager.ServerInstanceID() != serverInstanceID {
		return nil, errors.New("plugin service-session manager belongs to another server instance")
	}
	repository := &ProjectRepository{
		store: store, registry: registry, serverInstanceID: serverInstanceID,
		now: config.Now, entropy: config.Entropy, onDurableEventCommitted: config.OnDurableEventCommitted,
		serviceSessions: config.ServiceSessionManager, serviceTerminals: make(map[string]struct{}),
		serviceTerminalCodes:     make(map[string]string),
		servicePins:              make(map[string]servicePin),
		serviceLaunches:          make(map[string]launchRecord),
		settings:                 holder,
		gate:                     config.Gate,
		agentsAfterServerRestart: config.AgentsAfterServerRestart,
		onSettingFailure:         config.OnSettingFailure,
		pluginConfig:             config.PluginConfig,
	}
	choice, settingErr := ShutdownChoice(config.AgentsAfterServerRestart)
	if settingErr != nil && config.OnSettingFailure != nil {
		config.OnSettingFailure(settingErr)
	}
	if err := repository.reconcileServiceSessions(context.Background(), choice); err != nil {
		return nil, err
	}
	return repository, nil
}

func (repository *ProjectRepository) Get(ctx context.Context, pluginID string) (Enablement, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return Enablement{}, fmt.Errorf("plugin ID: %w", err)
	}
	return readProjectEnablement(ctx, repository.store.DB(), pluginID)
}

// List returns enabled records and disabled tombstones in plugin-ID order.
func (repository *ProjectRepository) List(ctx context.Context) ([]Enablement, error) {
	rows, err := repository.store.DB().QueryContext(ctx, enablementSelect+" ORDER BY plugin_id")
	if err != nil {
		return nil, fmt.Errorf("list plugin enablements: %w", err)
	}
	enablements := make([]Enablement, 0)
	for rows.Next() {
		enablement, scanErr := scanProjectEnablement(rows)
		if scanErr != nil {
			rows.Close()
			return nil, fmt.Errorf("scan plugin enablement: %w", scanErr)
		}
		enablements = append(enablements, enablement)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close plugin enablement rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list plugin enablements: %w", err)
	}
	for index := range enablements {
		if err := ValidateEnablement(enablements[index]); err != nil {
			return nil, fmt.Errorf("invalid stored enablement %q: %w", enablements[index].PluginID, err)
		}
	}
	return enablements, nil
}

// Status resolves one identity across the user registration and project
// enablement authorities. A disabled tombstone remains a known identity even
// after its user registration is removed.
func (repository *ProjectRepository) Status(ctx context.Context, pluginID string) (PluginStatus, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return PluginStatus{}, fmt.Errorf("plugin ID: %w", err)
	}
	var registration *Registration
	registered, err := repository.registry.Get(ctx, pluginID)
	if err == nil {
		registration = &registered
	} else if !errors.Is(err, ErrRegistrationNotFound) {
		return PluginStatus{}, err
	}
	var enablement *Enablement
	enabled, err := repository.Get(ctx, pluginID)
	if err == nil {
		enablement = &enabled
	} else if !errors.Is(err, ErrEnablementNotFound) {
		return PluginStatus{}, err
	}
	if registration == nil && enablement == nil {
		return PluginStatus{}, fmt.Errorf("%w: %s", ErrEnablementNotFound, pluginID)
	}
	return Evaluate(registration, enablement), nil
}

// Statuses returns the sorted union of bounded user registrations and project
// rows. Evaluate performs current safe manifest rereads without activation.
func (repository *ProjectRepository) Statuses(ctx context.Context) ([]PluginStatus, error) {
	registrations, err := repository.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	enablements, err := repository.List(ctx)
	if err != nil {
		return nil, err
	}
	if len(registrations) > MaxRegistrations || len(enablements) > MaxProjectEnablements {
		return nil, errors.New("plugin status source exceeds its configured bound")
	}
	statuses := make([]PluginStatus, 0, len(registrations)+len(enablements))
	registrationIndex, enablementIndex := 0, 0
	for registrationIndex < len(registrations) || enablementIndex < len(enablements) {
		switch {
		case enablementIndex == len(enablements) ||
			registrationIndex < len(registrations) &&
				registrations[registrationIndex].PluginID < enablements[enablementIndex].PluginID:
			statuses = append(statuses, Evaluate(&registrations[registrationIndex], nil))
			registrationIndex++
		case registrationIndex == len(registrations) ||
			enablements[enablementIndex].PluginID < registrations[registrationIndex].PluginID:
			statuses = append(statuses, Evaluate(nil, &enablements[enablementIndex]))
			enablementIndex++
		default:
			statuses = append(statuses, Evaluate(
				&registrations[registrationIndex], &enablements[enablementIndex],
			))
			registrationIndex++
			enablementIndex++
		}
	}
	return statuses, nil
}

// AdmitAgentEnrollment serializes an explicit BYOC join with enablement, like
// AdmitAgentBootstrap, but never admits a declared managed adapter: managed
// members are acquired by their service, not joined.
func (repository *ProjectRepository) AdmitAgentEnrollment(
	ctx context.Context, adapter ManagedAdapter,
	enroll func() error,
) error {
	if enroll == nil {
		return errors.New("agent enrollment is required")
	}
	repository.admissionMu.Lock()
	defer repository.admissionMu.Unlock()
	managed, err := repository.declaresManagedAdapter(ctx, adapter)
	if err != nil {
		return err
	}
	if managed {
		return chat.ErrForbidden
	}
	return enroll()
}

// declaresManagedAdapter reports whether any registered or pinned service
// declares this adapter tuple. Callers hold admissionMu.
func (repository *ProjectRepository) declaresManagedAdapter(ctx context.Context, adapter ManagedAdapter) (bool, error) {
	registrations, err := repository.registry.List(ctx)
	if err != nil {
		return false, err
	}
	managed := isBuiltInManagedAdapter(adapter)
	for _, registration := range registrations {
		if registration.ComponentKind != ComponentService {
			continue
		}
		for _, declared := range registration.ManagedAdapters {
			if declared.AdapterID == adapter.AdapterID && declared.SubjectNamespace == adapter.SubjectNamespace {
				managed = true
				break
			}
		}
	}
	repository.mu.Lock()
	for _, pin := range repository.servicePins {
		for _, declared := range pin.manifest.ManagedAdapters {
			if declared.AdapterID == adapter.AdapterID && declared.SubjectNamespace == adapter.SubjectNamespace {
				managed = true
				break
			}
		}
	}
	repository.mu.Unlock()
	return managed, nil
}

// AdmitAgentBootstrap keeps the authorization decision and logical-session
// creation on one side of every enable/disable commit. The callback must
// create exactly one agent session and must not acquire a plugin registry
// update lock.
func (repository *ProjectRepository) AdmitAgentBootstrap(
	ctx context.Context, adapter ManagedAdapter,
	issue func() error,
) error {
	if issue == nil {
		return errors.New("agent session issuer is required")
	}
	repository.admissionMu.Lock()
	defer repository.admissionMu.Unlock()
	managed, err := repository.declaresManagedAdapter(ctx, adapter)
	if err != nil {
		return err
	}
	if managed {
		enablements, err := repository.List(ctx)
		if err != nil {
			return err
		}
		allowed := false
		repository.mu.Lock()
		for _, enablement := range enablements {
			if !enablement.Enabled || enablement.ComponentKind != ComponentService {
				continue
			}
			pin, present := repository.servicePins[enablement.PluginID]
			if !present {
				continue
			}
			for _, declared := range pin.manifest.ManagedAdapters {
				if declared.AdapterID == adapter.AdapterID && declared.SubjectNamespace == adapter.SubjectNamespace && declared.AdapterVersion == adapter.AdapterVersion {
					allowed = true
					break
				}
			}
			if allowed {
				break
			}
		}
		repository.mu.Unlock()
		if !allowed {
			return chat.ErrForbidden
		}
	}
	return issue()
}

// Enable serializes registration observation and the reference-changing
// project commit under the same user-registry lock used by unregister.
func (repository *ProjectRepository) Enable(
	ctx context.Context,
	actor session.Session,
	pluginID string,
	request EnableRequest,
) (EnablementResult, error) {
	repository.admissionMu.Lock()
	defer repository.admissionMu.Unlock()
	if request.ExpectedRevision < 0 {
		return EnablementResult{}, fmt.Errorf("%w: expected revision cannot be negative", ErrEnablementInvalidRequest)
	}
	if request.ConfigPath != "" {
		return EnablementResult{}, fmt.Errorf("%w: config path is not a caller selection", ErrEnablementInvalidRequest)
	}
	var result EnablementResult
	err := repository.registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		manifest, err := loadSelectedManifest(registration, false)
		if err != nil {
			return err
		}
		if manifest.PluginID != registration.PluginID || manifest.ComponentKind != registration.ComponentKind {
			return errors.New("current manifest identity or component kind differs from its registration")
		}
		if manifest.ComponentKind == ComponentClient {
			return fmt.Errorf("%w: client components do not use project enablement", ErrEnablementInvalidRequest)
		}
		result, err = repository.enableLocked(ctx, actor, registration, manifest, request)
		return err
	})
	return result, err
}

func canonicalPluginConfigPath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("plugin config path must be absolute")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve plugin config path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("resolve plugin config path: %w", err)
	}
	canonical = filepath.Clean(canonical)
	if err := validateCanonicalPluginPath(canonical); err != nil {
		return "", fmt.Errorf("plugin config path: %w", err)
	}
	return canonical, nil
}

func (repository *ProjectRepository) enableLocked(
	ctx context.Context,
	actor session.Session,
	registration Registration,
	manifest Manifest,
	request EnableRequest,
) (EnablementResult, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return EnablementResult{}, ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return EnablementResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	if err := repository.authorizeOperator(ctx, tx, actor, now); err != nil {
		return EnablementResult{}, err
	}

	current, err := readProjectEnablement(ctx, tx, registration.PluginID)
	newRecord := errors.Is(err, ErrEnablementNotFound)
	if err != nil && !newRecord {
		return EnablementResult{}, err
	}
	stored := current
	if newRecord {
		if request.ExpectedRevision != 0 {
			return EnablementResult{}, fmt.Errorf("%w: expected %d, current record is absent", ErrEnablementRevisionConflict, request.ExpectedRevision)
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM plugin_enablements").Scan(&count); err != nil {
			return EnablementResult{}, fmt.Errorf("count project plugin enablements: %w", err)
		}
		if count >= MaxProjectEnablements {
			return EnablementResult{}, fmt.Errorf("project plugin enablements exceed %d entries", MaxProjectEnablements)
		}
		current = Enablement{
			PluginID: registration.PluginID, ComponentKind: manifest.ComponentKind,
			RegistrationPath: registration.ManifestPath, RegistrationRevision: registration.Revision,
			Revision: 1, EnabledAt: now, UpdatedAt: now,
		}
		if manifest.ComponentKind == ComponentService {
			current.ServiceID, err = identity.GenerateFrom("svc", repository.entropy)
			if err != nil {
				return EnablementResult{}, fmt.Errorf("generate stable plugin service ID: %w", err)
			}
		}
	} else {
		if request.ExpectedRevision != current.Revision {
			return EnablementResult{}, fmt.Errorf("%w: expected %d, current %d", ErrEnablementRevisionConflict, request.ExpectedRevision, current.Revision)
		}
		if current.ComponentKind != manifest.ComponentKind {
			return EnablementResult{}, fmt.Errorf("%w: stored %q, current %q", ErrEnablementComponentConflict, current.ComponentKind, manifest.ComponentKind)
		}
		// Enablement is keyed by plugin identity, not the current selection.
		// Repeating enable after an install must not fence an unchanged running
		// service or change its pinned bundle. A disabled service may be enabled
		// from the new selection, but execution still uses this server's pin.
		if current.Enabled {
			return EnablementResult{Enablement: cloneEnablement(current)}, nil
		}
		current.Revision++
		current.UpdatedAt = now
	}

	candidate := current
	candidate.Enabled = true
	candidate.DisabledAt = time.Time{}
	candidate.ConfigPath = filepath.Join(repository.registry.root, ".teamup", "plugin-config", manifest.PluginID, "active")
	candidate.RegistrationPath = registration.ManifestPath
	candidate.RegistrationRevision = registration.Revision
	if err := ValidateEnablementAgainst(candidate, registration, manifest); err != nil {
		return EnablementResult{}, fmt.Errorf("%w: %v", ErrEnablementInvalidRequest, err)
	}
	if !newRecord && equalPersistedEnablement(candidate, stored) {
		return EnablementResult{Enablement: cloneEnablement(stored)}, nil
	}
	if err := writeProjectEnablement(ctx, tx, candidate, !newRecord); err != nil {
		return EnablementResult{}, err
	}
	fencedSessionID, err := repository.fenceCurrentServiceSessionTx(
		ctx, tx, candidate.ServiceID, "", "enablement_changed", now,
	)
	if err != nil {
		return EnablementResult{}, err
	}
	if err := repository.appendEnablementEvent(ctx, tx, actor, candidate, now); err != nil {
		return EnablementResult{}, err
	}
	if err := repository.appendEnablementActivity(ctx, tx, actor, "plugin.enable", candidate, now); err != nil {
		return EnablementResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return EnablementResult{}, fmt.Errorf("commit plugin enablement: %w", err)
	}
	if fencedSessionID != "" {
		_, _ = repository.serviceSessions.RevokeID(fencedSessionID)
	}
	repository.notifyDurableEventCommitted(candidate)
	return EnablementResult{Enablement: cloneEnablement(candidate), Changed: true}, nil
}

// Disable is directly idempotent. It preserves the complete row as a
// tombstone, including the stable service identity.
func (repository *ProjectRepository) Disable(
	ctx context.Context,
	actor session.Session,
	pluginID string,
) (EnablementResult, error) {
	repository.admissionMu.Lock()
	defer repository.admissionMu.Unlock()
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return EnablementResult{}, fmt.Errorf("plugin ID: %w", err)
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return EnablementResult{}, ErrEnablementDraining
	}
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return EnablementResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	if err := repository.authorizeOperator(ctx, tx, actor, now); err != nil {
		return EnablementResult{}, err
	}
	current, err := readProjectEnablement(ctx, tx, pluginID)
	if err != nil {
		return EnablementResult{}, err
	}
	if !current.Enabled {
		return EnablementResult{Enablement: cloneEnablement(current)}, nil
	}
	candidate := current
	candidate.Enabled = false
	candidate.Revision++
	candidate.DisabledAt = now
	candidate.UpdatedAt = now
	if err := ValidateEnablement(candidate); err != nil {
		return EnablementResult{}, fmt.Errorf("validate disabled plugin tombstone: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE plugin_enablements
SET enabled = 0, revision = ?, updated_at_us = ?, disabled_at_us = ?
WHERE plugin_id = ? AND revision = ?`,
		candidate.Revision, now.UnixMicro(), now.UnixMicro(), pluginID, current.Revision)
	if err != nil {
		return EnablementResult{}, fmt.Errorf("disable plugin: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return EnablementResult{}, fmt.Errorf("inspect plugin disable: %w", err)
	}
	if changed != 1 {
		return EnablementResult{}, ErrEnablementRevisionConflict
	}
	fencedSessionID, err := repository.fenceCurrentServiceSessionTx(
		ctx, tx, candidate.ServiceID, "", "plugin_disabled", now,
	)
	if err != nil {
		return EnablementResult{}, err
	}
	if err := repository.appendEnablementEvent(ctx, tx, actor, candidate, now); err != nil {
		return EnablementResult{}, err
	}
	if candidate.ComponentKind == ComponentService {
		var generation int64
		err := tx.QueryRowContext(ctx, `SELECT generation FROM plugin_service_generations WHERE service_id=?`, candidate.ServiceID).Scan(&generation)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return EnablementResult{}, err
		}
		if err == nil {
			sequence, err := repository.appendLifecycleEvent(ctx, tx, ServiceSession{ServiceID: candidate.ServiceID, Generation: generation}, "service.runtime.updated", "uninstalled")
			if err != nil {
				return EnablementResult{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_generations SET runtime_state='uninstalled',runtime_state_sequence=? WHERE service_id=?`, sequence, candidate.ServiceID); err != nil {
				return EnablementResult{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_resources WHERE service_id=?`, candidate.ServiceID); err != nil {
			return EnablementResult{}, err
		}
	}
	if err := repository.appendEnablementActivity(ctx, tx, actor, "plugin.disable", candidate, now); err != nil {
		return EnablementResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return EnablementResult{}, fmt.Errorf("commit plugin disablement: %w", err)
	}
	if fencedSessionID != "" {
		_, _ = repository.serviceSessions.RevokeID(fencedSessionID)
	}
	repository.notifyDurableEventCommitted(candidate)
	return EnablementResult{Enablement: cloneEnablement(candidate), Changed: true}, nil
}

func (repository *ProjectRepository) notifyDurableEventCommitted(enablement Enablement) {
	if enablement.ComponentKind == ComponentService && repository.onDurableEventCommitted != nil {
		repository.onDurableEventCommitted()
	}
}

// appendEnablementEvent makes snapshot-visible service configuration changes
// observable through the durable cursor. Non-service enablements are not in
// the room snapshot and remain represented by project activity only.
func (repository *ProjectRepository) appendEnablementEvent(
	ctx context.Context,
	tx *sql.Tx,
	actor session.Session,
	enablement Enablement,
	now time.Time,
) error {
	if enablement.ComponentKind != ComponentService {
		return nil
	}
	eventID, err := identity.GenerateFrom("evt", repository.entropy)
	if err != nil {
		return fmt.Errorf("generate plugin enablement event ID: %w", err)
	}
	payload, err := json.Marshal(struct {
		PluginID string `json:"plugin_id"`
		Enabled  bool   `json:"enabled"`
	}{PluginID: enablement.PluginID, Enabled: enablement.Enabled})
	if err != nil {
		return fmt.Errorf("encode plugin enablement event: %w", err)
	}
	var memberID any
	if actor.ActingMemberID != "" {
		memberID = actor.ActingMemberID
	}
	sequence, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(
sequence, event_id, event_type, schema_version, committed_at_us, actor_role,
actor_member_id, affected_entity_type, affected_entity_id, affected_revision,
operation, payload_json
) VALUES(?, ?, 'service.enablement.updated', 1, ?, 'operator', ?, 'service', ?, ?, 'replace', ?)`,
		sequence, eventID, now.UnixMicro(), memberID, enablement.ServiceID, enablement.Revision, string(payload))
	if err != nil {
		return fmt.Errorf("append plugin enablement event: %w", err)
	}
	return nil
}

// BeginDrain waits for an in-flight mutation and permanently closes this
// repository to later writes. The return value reports the first transition.
func (repository *ProjectRepository) BeginDrain() bool {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return false
	}
	repository.draining = true
	return true
}

func (repository *ProjectRepository) authorizeOperatorCurrent(ctx context.Context, actor session.Session) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return ErrEnablementDraining
	}
	return repository.authorizeOperator(ctx, repository.store.DB(), actor, repository.now().UTC())
}

func (repository *ProjectRepository) authorizeOperator(
	ctx context.Context,
	querier projectEnablementQuerier,
	actor session.Session,
	now time.Time,
) error {
	if actor.ID == "" || actor.ServerInstanceID != repository.serverInstanceID ||
		actor.Role != session.RoleOperator || actor.Status != session.StatusActive {
		return ErrEnablementForbidden
	}
	var role, status string
	var memberID sql.NullString
	err := querier.QueryRowContext(ctx, `SELECT role, acting_member_id, status
FROM logical_sessions
WHERE session_id = ? AND server_instance_id = ? AND expires_at_us > ?`,
		actor.ID, repository.serverInstanceID, now.UnixMicro()).Scan(&role, &memberID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEnablementForbidden
	}
	if err != nil {
		return fmt.Errorf("authorize plugin operator session: %w", err)
	}
	storedMemberID := ""
	if memberID.Valid {
		storedMemberID = memberID.String
	}
	if role != string(session.RoleOperator) || status != string(session.StatusActive) || storedMemberID != actor.ActingMemberID {
		return ErrEnablementForbidden
	}
	return nil
}

func (repository *ProjectRepository) appendEnablementActivity(
	ctx context.Context,
	tx *sql.Tx,
	actor session.Session,
	action string,
	enablement Enablement,
	now time.Time,
) error {
	activityID, err := identity.GenerateFrom("act", repository.entropy)
	if err != nil {
		return fmt.Errorf("generate plugin activity ID: %w", err)
	}
	summary, err := json.Marshal(struct {
		Revision      int64         `json:"revision"`
		Enabled       bool          `json:"enabled"`
		ComponentKind ComponentKind `json:"component_kind"`
		ServiceID     string        `json:"service_id,omitempty"`
	}{
		Revision: enablement.Revision, Enabled: enablement.Enabled,
		ComponentKind: enablement.ComponentKind, ServiceID: enablement.ServiceID,
	})
	if err != nil {
		return fmt.Errorf("encode plugin activity summary: %w", err)
	}
	var memberID any
	if actor.ActingMemberID != "" {
		memberID = actor.ActingMemberID
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO activity_records(
activity_id, occurred_at_us, actor_role, actor_member_id, action,
target_type, target_id, outcome, summary_json
) VALUES(?, ?, 'operator', ?, ?, 'plugin', ?, 'succeeded', ?)`,
		activityID, now.UnixMicro(), memberID, action, enablement.PluginID, string(summary))
	if err != nil {
		return fmt.Errorf("append %s activity: %w", action, err)
	}
	return nil
}

const enablementSelect = `SELECT plugin_id, component_kind, service_id, enabled,
config_path, approved_registration_path,
approved_registration_revision, revision, created_at_us, updated_at_us,
disabled_at_us FROM plugin_enablements`

type projectEnablementQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type projectEnablementScanner interface {
	Scan(...any) error
}

func readProjectEnablement(ctx context.Context, querier projectEnablementQuerier, pluginID string) (Enablement, error) {
	enablement, err := scanProjectEnablement(querier.QueryRowContext(ctx, enablementSelect+" WHERE plugin_id = ?", pluginID))
	if errors.Is(err, sql.ErrNoRows) {
		return Enablement{}, fmt.Errorf("%w: %s", ErrEnablementNotFound, pluginID)
	}
	if err != nil {
		return Enablement{}, fmt.Errorf("read plugin enablement: %w", err)
	}
	if err := ValidateEnablement(enablement); err != nil {
		return Enablement{}, fmt.Errorf("invalid stored enablement %q: %w", pluginID, err)
	}
	return enablement, nil
}

func scanProjectEnablement(scanner projectEnablementScanner) (Enablement, error) {
	var enablement Enablement
	var serviceID, configPath sql.NullString
	var enabled int
	var createdAtUS, updatedAtUS int64
	var disabledAtUS sql.NullInt64
	if err := scanner.Scan(
		&enablement.PluginID, &enablement.ComponentKind, &serviceID, &enabled,
		&configPath, &enablement.RegistrationPath,
		&enablement.RegistrationRevision, &enablement.Revision,
		&createdAtUS, &updatedAtUS, &disabledAtUS,
	); err != nil {
		return Enablement{}, err
	}
	if serviceID.Valid {
		enablement.ServiceID = serviceID.String
	}
	if configPath.Valid {
		enablement.ConfigPath = configPath.String
	}
	enablement.Enabled = enabled == 1
	enablement.EnabledAt = time.UnixMicro(createdAtUS).UTC()
	enablement.UpdatedAt = time.UnixMicro(updatedAtUS).UTC()
	if disabledAtUS.Valid {
		enablement.DisabledAt = time.UnixMicro(disabledAtUS.Int64).UTC()
	}
	return enablement, nil
}

func writeProjectEnablement(ctx context.Context, tx *sql.Tx, enablement Enablement, update bool) error {
	serviceID := nullablePluginString(enablement.ServiceID)
	configPath := nullablePluginString(enablement.ConfigPath)
	if update {
		result, err := tx.ExecContext(ctx, `UPDATE plugin_enablements SET
component_kind = ?, service_id = ?, enabled = 1, config_path = ?,
approved_registration_path = ?, approved_registration_revision = ?, revision = ?,
updated_at_us = ?, disabled_at_us = NULL
WHERE plugin_id = ? AND revision = ?`,
			enablement.ComponentKind, serviceID, configPath,
			enablement.RegistrationPath, enablement.RegistrationRevision, enablement.Revision,
			enablement.UpdatedAt.UnixMicro(), enablement.PluginID, enablement.Revision-1)
		if err != nil {
			return fmt.Errorf("update plugin enablement: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("inspect plugin enablement update: %w", err)
		}
		if changed != 1 {
			return ErrEnablementRevisionConflict
		}
	} else {
		_, err := tx.ExecContext(ctx, `INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled, config_path,
approved_registration_path, approved_registration_revision, revision,
created_at_us, updated_at_us, disabled_at_us
) VALUES(?, ?, ?, 1, ?, ?, ?, ?, ?, ?, NULL)`,
			enablement.PluginID, enablement.ComponentKind, serviceID,
			configPath, enablement.RegistrationPath, enablement.RegistrationRevision,
			enablement.Revision, enablement.EnabledAt.UnixMicro(), enablement.UpdatedAt.UnixMicro())
		if err != nil {
			return fmt.Errorf("insert plugin enablement: %w", err)
		}
	}
	return nil
}

func nullablePluginString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func cloneEnablement(value Enablement) Enablement {
	return value
}

func equalPersistedEnablement(left, right Enablement) bool {
	return left.PluginID == right.PluginID && left.ComponentKind == right.ComponentKind &&
		left.ServiceID == right.ServiceID &&
		left.ConfigPath == right.ConfigPath && left.RegistrationPath == right.RegistrationPath &&
		left.RegistrationRevision == right.RegistrationRevision && left.Enabled == right.Enabled &&
		left.EnabledAt.Equal(right.EnabledAt) && left.DisabledAt.Equal(right.DisabledAt)
}
