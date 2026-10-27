package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
)

var (
	ErrServiceSessionConflict = errors.New("another service session is current")
	ErrServiceSessionFence    = errors.New("service session is not current")
	ErrServiceNotEnabled      = errors.New("service plugin is not enabled")
)

// ServiceBootstrap is the one-time secret-bearing result passed to a launched
// service. The handle must never be persisted, logged, or placed in argv.
type ServiceBootstrap struct {
	Issued             session.Issued
	PluginID           string
	ServiceID          string
	ConfigPath         string
	Entrypoint         Entrypoint
	Operations         []Operation
	PublishedResources []PublishedResource
	Generation         int64
	Version            string
	ManifestPath       string
}

// LaunchPurpose records why a service session was issued. It is fixed when
// the session is issued and lives only as long as that session.
type LaunchPurpose string

const (
	// LaunchServerStart is the automatic start of an enabled service when the
	// server starts.
	LaunchServerStart LaunchPurpose = "server_start"
	// LaunchRequested is an owner's Start, Restart or Enable.
	LaunchRequested LaunchPurpose = "requested"
	// LaunchRecovery is a relaunch after unexpected process loss.
	LaunchRecovery LaunchPurpose = "recovery"
)

// AgentsAfterServerRestart is the project setting that decides whether
// managed agents come back after the server stops and starts again.
type AgentsAfterServerRestart string

const (
	// AgentsOff brings no managed agent back by itself.
	AgentsOff AgentsAfterServerRestart = "off"
	// AgentsLastState keeps each binding's running intent as it was at the stop.
	AgentsLastState AgentsAfterServerRestart = "last_state"
	// AgentsOn brings back every eligible binding at the next server start.
	AgentsOn AgentsAfterServerRestart = "on"
)

// DefaultAgentsAfterServerRestart is the owner-chosen default.
const DefaultAgentsAfterServerRestart = AgentsLastState

// ParseAgentsAfterServerRestart accepts exactly one of the three values.
func ParseAgentsAfterServerRestart(value string) (AgentsAfterServerRestart, error) {
	switch choice := AgentsAfterServerRestart(value); choice {
	case AgentsOff, AgentsLastState, AgentsOn:
		return choice, nil
	default:
		return "", fmt.Errorf("agents_after_server_restart must be off, last_state or on, not %q", value)
	}
}

// Close codes for a server stop. A graceful stop under off and every stop
// found open at the next start under off are counted as intentional; the
// others keep running intent.
const (
	closeServerShutdown         = "server_shutdown"
	closeServerShutdownRetained = "server_shutdown_retained"
	closeServerRestart          = "server_restart"
)

// gracefulStopCode classifies a graceful server stop once, from the choice
// captured when shutdown began.
func gracefulStopCode(choice AgentsAfterServerRestart) string {
	if choice == AgentsOff {
		return closeServerShutdown
	}
	return closeServerShutdownRetained
}

// abruptStopCode classifies a session left open by a lost server, once, from
// the setting in effect at the next start.
func abruptStopCode(choice AgentsAfterServerRestart) string {
	if choice == AgentsOff {
		return closeServerShutdown
	}
	return closeServerRestart
}

// ShutdownChoice captures the setting once when shutdown begins. A read or
// validation failure is returned with the counted choice off, so the stop is
// counted rather than silently retained; the caller logs the error.
func ShutdownChoice(read func() (AgentsAfterServerRestart, error)) (AgentsAfterServerRestart, error) {
	if read == nil {
		return DefaultAgentsAfterServerRestart, nil
	}
	choice, err := read()
	if err != nil {
		return AgentsOff, fmt.Errorf("read agents_after_server_restart; counting this stop: %w", err)
	}
	if _, err := ParseAgentsAfterServerRestart(string(choice)); err != nil {
		return AgentsOff, fmt.Errorf("invalid agents_after_server_restart; counting this stop: %w", err)
	}
	return choice, nil
}

// launchRecord is what a session's service context reports about its launch.
type launchRecord struct {
	purpose LaunchPurpose
	agents  AgentsAfterServerRestart
}

// servicePin is the validated bundle a service was last launched from. A
// requested launch replaces it with the bundle selected when the request was
// admitted; crash recovery relaunches it unchanged. The registration
// fingerprints are checked again before each execution, so a missing or
// modified bundle fails rather than switching to a later selection.
type servicePin struct {
	registration Registration
	manifest     Manifest
}

// ServiceSession is a secret-free authenticated service projection.
type ServiceSession struct {
	Session            session.Session
	PluginID           string
	ServiceID          string
	EnablementRevision int64
	Generation         int64
}

// ServiceContext is the current enabled service generation and its durable
// intentional-stop authority. It contains no service credential or session
// identifier.
//
// LaunchPurpose and AgentsAfterServerRestart are fixed when the session is
// issued: a manager promotes agents under the on setting only in a session
// launched by the server start.
type ServiceContext struct {
	ServiceID                string                   `json:"service_id"`
	ServiceGeneration        int64                    `json:"service_generation"`
	EnablementRevision       int64                    `json:"enablement_revision"`
	IntentionalStopCount     int64                    `json:"intentional_stop_count"`
	AgentsAfterServerRestart AgentsAfterServerRestart `json:"agents_after_server_restart"`
	LaunchPurpose            LaunchPurpose            `json:"launch_purpose"`
	// Config is the room's current configuration revision with only the
	// sections this plugin uses. Unlike the two settings above it follows the
	// room, not the launch. Absent when the room offers none.
	Config *PluginConfig `json:"config,omitempty"`
}

// IssueServiceSession creates one current process-local service session from
// the launched bundle, or from the selected bundle when the service has not
// been launched in this server instance. It never starts a process.
func (repository *ProjectRepository) IssueServiceSession(
	ctx context.Context, pluginID string, purpose LaunchPurpose,
) (ServiceBootstrap, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return ServiceBootstrap{}, fmt.Errorf("plugin ID: %w", err)
	}
	switch purpose {
	case LaunchServerStart, LaunchRequested, LaunchRecovery:
	default:
		return ServiceBootstrap{}, fmt.Errorf("invalid launch purpose %q", purpose)
	}
	// The setting is fixed for the session's lifetime. A failed read records
	// off, so this session promotes nothing, and the launch continues.
	agents, settingErr := ShutdownChoice(repository.agentsAfterServerRestart)
	if settingErr != nil && repository.onSettingFailure != nil {
		repository.onSettingFailure(settingErr)
	}
	launch := launchRecord{purpose: purpose, agents: agents}
	repository.mu.Lock()
	pin, pinned := repository.servicePins[pluginID]
	repository.mu.Unlock()
	if pinned {
		return repository.issuePinnedServiceSession(ctx, pluginID, pin, launch)
	}
	var bootstrap ServiceBootstrap
	err := repository.registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		if err := validateBundleFingerprint(registration); err != nil {
			return err
		}
		manifest, err := loadSelectedManifest(registration, false)
		if err != nil {
			return err
		}
		repository.mu.Lock()
		defer repository.mu.Unlock()
		if repository.draining {
			return ErrEnablementDraining
		}
		enablement, err := readProjectEnablement(ctx, repository.store.DB(), pluginID)
		if err != nil {
			return err
		}
		if !enablement.Enabled || enablement.ComponentKind != ComponentService {
			return ErrServiceNotEnabled
		}
		if existing, present := repository.servicePins[pluginID]; present {
			pin = existing
		} else {
			if status := evaluateResolvedManifest(registration, enablement, manifest); status.State != PluginStateInactive {
				return ErrEnablementComponentConflict
			}
			pin = servicePin{registration: registration, manifest: manifest}
			repository.servicePins[pluginID] = pin
		}
		return repository.issuePinnedServiceSessionLocked(ctx, enablement, pin, launch, &bootstrap)
	})
	return bootstrap, err
}

// captureSelectedPin reads and fully validates the currently selected bundle
// for a requested launch, without issuing a session or changing the launched
// bundle. A refusal leaves a running service untouched.
func (repository *ProjectRepository) captureSelectedPin(ctx context.Context, pluginID string) (servicePin, error) {
	var pin servicePin
	err := repository.registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		if err := validateBundleFingerprint(registration); err != nil {
			return err
		}
		manifest, err := loadSelectedManifest(registration, false)
		if err != nil {
			return err
		}
		repository.mu.Lock()
		defer repository.mu.Unlock()
		if repository.draining {
			return ErrEnablementDraining
		}
		enablement, err := readProjectEnablement(ctx, repository.store.DB(), pluginID)
		if err != nil {
			return err
		}
		if !enablement.Enabled || enablement.ComponentKind != ComponentService {
			return ErrServiceNotEnabled
		}
		if status := evaluateResolvedManifest(registration, enablement, manifest); status.State != PluginStateInactive {
			return ErrEnablementComponentConflict
		}
		pin = servicePin{registration: registration, manifest: manifest}
		return nil
	})
	return pin, err
}

// replacePin makes a captured bundle the launched bundle. Only a requested
// launch calls it, after the previous process is proven gone.
func (repository *ProjectRepository) replacePin(pluginID string, pin servicePin) {
	repository.mu.Lock()
	repository.servicePins[pluginID] = pin
	repository.mu.Unlock()
}

func (repository *ProjectRepository) issuePinnedServiceSession(
	ctx context.Context, pluginID string, pin servicePin, launch launchRecord,
) (ServiceBootstrap, error) {
	// Do not trust a path merely because it was validated at first activation.
	// Installer-owned bundles are immutable, and this check detects accidental
	// deletion or mutation before another generation can execute.
	if err := validateBundleFingerprint(pin.registration); err != nil {
		return ServiceBootstrap{}, err
	}
	if _, err := loadSelectedManifest(pin.registration, false); err != nil {
		return ServiceBootstrap{}, err
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return ServiceBootstrap{}, ErrEnablementDraining
	}
	enablement, err := readProjectEnablement(ctx, repository.store.DB(), pluginID)
	if err != nil {
		return ServiceBootstrap{}, err
	}
	if !enablement.Enabled || enablement.ComponentKind != ComponentService {
		return ServiceBootstrap{}, ErrServiceNotEnabled
	}
	var bootstrap ServiceBootstrap
	if err := repository.issuePinnedServiceSessionLocked(ctx, enablement, pin, launch, &bootstrap); err != nil {
		return ServiceBootstrap{}, err
	}
	return bootstrap, nil
}

func (repository *ProjectRepository) issuePinnedServiceSessionLocked(
	ctx context.Context, enablement Enablement, pin servicePin, launch launchRecord, bootstrap *ServiceBootstrap,
) error {
	if err := repository.issueServiceSessionLocked(ctx, enablement, bootstrap); err != nil {
		return err
	}
	repository.serviceLaunches[bootstrap.Issued.Session.ID] = launch
	bootstrap.Entrypoint = Entrypoint{
		Executable: pin.manifest.Entrypoint.Executable,
		Arguments:  append([]string(nil), pin.manifest.Entrypoint.Arguments...),
	}
	bootstrap.Operations = cloneOperations(pin.manifest.Operations)
	bootstrap.PublishedResources = append([]PublishedResource(nil), pin.manifest.PublishedResources...)
	bootstrap.Version = pin.manifest.PluginVersion
	bootstrap.ManifestPath = pin.manifest.Path
	return nil
}

func (repository *ProjectRepository) issueServiceSessionLocked(
	ctx context.Context,
	enablement Enablement,
	bootstrap *ServiceBootstrap,
) error {
	now := repository.now().UTC()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	if err := repository.retireStaleServiceSession(ctx, tx, enablement.ServiceID, now); err != nil {
		return err
	}
	issued, err := repository.serviceSessions.Issue(session.IssueRequest{
		Role: session.RoleService, ActingServiceID: enablement.ServiceID,
	})
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = repository.serviceSessions.Revoke(issued.Handle)
		}
	}()
	var generation int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM plugin_service_generations WHERE service_id=?),0)+1`, enablement.ServiceID).Scan(&generation); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_service_generations(service_id,generation,runtime_state)
VALUES(?,?,'starting') ON CONFLICT(service_id) DO UPDATE SET generation=excluded.generation,runtime_state='starting',runtime_state_sequence=NULL`, enablement.ServiceID, generation); err != nil {
		return fmt.Errorf("advance service generation: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us, generation
) VALUES(?, ?, ?, ?, 'active', ?, ?, ?, ?)`,
		issued.Session.ID, enablement.ServiceID, enablement.Revision, repository.serverInstanceID,
		issued.Session.IssuedAt.UnixMicro(), issued.Session.LastRenewedAt.UnixMicro(), issued.Session.ExpiresAt.UnixMicro(), generation)
	if err != nil {
		return fmt.Errorf("insert plugin service session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_service_current_sessions(service_id, session_id)
VALUES(?, ?)`, enablement.ServiceID, issued.Session.ID); err != nil {
		return fmt.Errorf("set current plugin service session: %w", err)
	}
	startingSequence, err := repository.appendLifecycleEvent(ctx, tx, ServiceSession{ServiceID: enablement.ServiceID, Generation: generation}, "service.runtime.updated", "starting")
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_generations SET runtime_state_sequence=? WHERE service_id=?`, startingSequence, enablement.ServiceID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plugin service session: %w", err)
	}
	committed = true
	repository.notifyCommandEventCommitted()
	*bootstrap = ServiceBootstrap{
		Issued: issued, PluginID: enablement.PluginID, ServiceID: enablement.ServiceID,
		ConfigPath: enablement.ConfigPath,
		Generation: generation,
	}
	return nil
}

func (repository *ProjectRepository) retireStaleServiceSession(
	ctx context.Context,
	tx *sql.Tx,
	serviceID string,
	now time.Time,
) error {
	var sessionID, status string
	var expiresAtUS int64
	err := tx.QueryRowContext(ctx, `SELECT s.session_id, s.status, s.expires_at_us
FROM plugin_service_current_sessions c
JOIN plugin_service_sessions s ON s.session_id = c.session_id
WHERE c.service_id = ?`, serviceID).Scan(&sessionID, &status, &expiresAtUS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read current plugin service session: %w", err)
	}
	if status == string(session.StatusActive) && now.UnixMicro() < expiresAtUS {
		return ErrServiceSessionConflict
	}
	if status == string(session.StatusActive) {
		if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_sessions
SET status = 'expired', closed_at_us = max(?, last_renewed_at_us, issued_at_us), close_code = 'lease_expired'
WHERE session_id = ? AND status = 'active'`, now.UnixMicro(), sessionID); err != nil {
			return fmt.Errorf("expire stale plugin service session: %w", err)
		}
		var closedAtUS int64
		if err := tx.QueryRowContext(ctx, "SELECT closed_at_us FROM plugin_service_sessions WHERE session_id = ?", sessionID).Scan(&closedAtUS); err != nil {
			return fmt.Errorf("read expired plugin service timestamp: %w", err)
		}
		if err := repository.resolveCommandsForLostServiceSessionTx(ctx, tx, sessionID, time.UnixMicro(closedAtUS).UTC()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM plugin_service_current_sessions WHERE service_id = ? AND session_id = ?",
		serviceID, sessionID,
	); err != nil {
		return fmt.Errorf("clear stale plugin service session: %w", err)
	}
	return nil
}

// AuthenticateService renews and durably fences one enabled service request.
func (repository *ProjectRepository) AuthenticateService(
	ctx context.Context,
	credential session.Credential,
) (ServiceSession, error) {
	service, _, err := repository.authenticateService(ctx, credential, false, false)
	return service, err
}

// AuthenticateServiceFinalizer renews a current enabled service during drain
// without authorizing any new work. Finalizer transactions recheck its fence.
func (repository *ProjectRepository) AuthenticateServiceFinalizer(ctx context.Context, credential session.Credential) (ServiceSession, error) {
	service, _, err := repository.authenticateService(ctx, credential, true, false)
	return service, err
}

// ServiceContext authenticates and renews the current enabled service
// generation, then reads its cumulative intentional-stop count in the same
// repository transaction. Retained service-session rows are the sole source;
// no second lifecycle ledger is maintained.
func (repository *ProjectRepository) ServiceContext(
	ctx context.Context,
	credential session.Credential,
) (ServiceContext, error) {
	service, intentionalStopCount, err := repository.authenticateService(ctx, credential, false, true)
	if err != nil {
		return ServiceContext{}, err
	}
	repository.mu.Lock()
	launch, recorded := repository.serviceLaunches[service.Session.ID]
	repository.mu.Unlock()
	if !recorded {
		return ServiceContext{}, ErrServiceSessionFence
	}
	return ServiceContext{
		ServiceID: service.ServiceID, ServiceGeneration: service.Generation, EnablementRevision: service.EnablementRevision,
		IntentionalStopCount:     intentionalStopCount,
		AgentsAfterServerRestart: launch.agents, LaunchPurpose: launch.purpose,
		Config: repository.config(service.PluginID),
	}, nil
}

// LookupService validates the current service generation without renewing its
// lease. Long-lived read streams use it so received bytes never become lease
// heartbeat evidence.
func (repository *ProjectRepository) LookupService(
	ctx context.Context,
	credential session.Credential,
) (ServiceSession, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining {
		return ServiceSession{}, ErrEnablementDraining
	}
	snapshot, err := repository.serviceSessions.Lookup(credential)
	if err != nil {
		return ServiceSession{}, err
	}
	if snapshot.Role != session.RoleService || snapshot.ActingServiceID == "" {
		return ServiceSession{}, ErrServiceSessionFence
	}
	var pluginID string
	var enablementRevision int64
	var generation int64
	err = repository.store.DB().QueryRowContext(ctx, `SELECT e.plugin_id, e.revision, s.generation
FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c
  ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.session_id = ? AND s.service_id = ? AND s.server_instance_id = ?
  AND s.status = 'active' AND s.expires_at_us > ?
  AND e.enabled = 1 AND e.revision = s.enablement_revision`, snapshot.ID,
		snapshot.ActingServiceID, repository.serverInstanceID, repository.now().UTC().UnixMicro()).
		Scan(&pluginID, &enablementRevision, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceSession{}, ErrServiceSessionFence
	}
	if err != nil {
		return ServiceSession{}, fmt.Errorf("lookup plugin service session: %w", err)
	}
	return ServiceSession{Session: snapshot, PluginID: pluginID, ServiceID: snapshot.ActingServiceID,
		EnablementRevision: enablementRevision, Generation: generation}, nil
}

func (repository *ProjectRepository) authenticateService(
	ctx context.Context,
	credential session.Credential,
	allowDuringDrain bool,
	readIntentionalStopCount bool,
) (ServiceSession, int64, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining && !allowDuringDrain {
		return ServiceSession{}, 0, ErrEnablementDraining
	}
	snapshot, err := repository.serviceSessions.Authenticate(credential)
	if err != nil {
		return ServiceSession{}, 0, err
	}
	if snapshot.Role != session.RoleService || snapshot.ActingServiceID == "" {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, ErrServiceSessionFence
	}
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	result, err := tx.ExecContext(ctx, `UPDATE plugin_service_sessions SET
last_renewed_at_us = ?, expires_at_us = ?
WHERE session_id = ? AND service_id = ? AND server_instance_id = ? AND status = 'active'
AND EXISTS (SELECT 1 FROM plugin_service_current_sessions c
            WHERE c.service_id = ? AND c.session_id = ?)
AND EXISTS (SELECT 1 FROM plugin_enablements e
            WHERE e.service_id = ? AND e.enabled = 1
              AND e.revision = plugin_service_sessions.enablement_revision)`,
		snapshot.LastRenewedAt.UnixMicro(), snapshot.ExpiresAt.UnixMicro(),
		snapshot.ID, snapshot.ActingServiceID, repository.serverInstanceID,
		snapshot.ActingServiceID, snapshot.ID, snapshot.ActingServiceID)
	if err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, fmt.Errorf("renew plugin service session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, ErrServiceSessionFence
	}
	var pluginID string
	var enablementRevision, generation int64
	if err := tx.QueryRowContext(ctx,
		`SELECT e.plugin_id,e.revision,s.generation FROM plugin_enablements e JOIN plugin_service_sessions s ON s.service_id=e.service_id AND s.session_id=? WHERE e.service_id=?`, snapshot.ID, snapshot.ActingServiceID,
	).Scan(&pluginID, &enablementRevision, &generation); err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, fmt.Errorf("resolve plugin service identity: %w", err)
	}
	var intentionalStopCount int64
	if readIntentionalStopCount {
		if err := tx.QueryRowContext(ctx, `SELECT count(*)
FROM plugin_service_sessions
WHERE service_id = ? AND close_code IN ('server_shutdown', 'plugin_disabled', 'operator_stop')`,
			snapshot.ActingServiceID,
		).Scan(&intentionalStopCount); err != nil {
			_, _ = repository.serviceSessions.Revoke(credential)
			return ServiceSession{}, 0, fmt.Errorf("read service intentional-stop count: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, 0, fmt.Errorf("commit plugin service renewal: %w", err)
	}
	return ServiceSession{
		Session: snapshot, PluginID: pluginID, ServiceID: snapshot.ActingServiceID,
		EnablementRevision: enablementRevision, Generation: generation,
	}, intentionalStopCount, nil
}

// RevokeServiceSession fences a known service before its owned process is
// stopped. It is idempotent when no current session exists.
func (repository *ProjectRepository) RevokeServiceSession(ctx context.Context, serviceID, code string) error {
	if err := identity.Validate(serviceID, "svc"); err != nil {
		return fmt.Errorf("service ID: %w", err)
	}
	if code == "" || len(code) > 64 {
		return errors.New("service session close code must contain 1 to 64 bytes")
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	return repository.revokeServiceSessionLocked(ctx, serviceID, "", code, repository.now().UTC())
}

// RevokeServiceSessionIfCurrent fences only the named generation. An exit
// callback from an older owned process must never revoke its replacement.
func (repository *ProjectRepository) RevokeServiceSessionIfCurrent(
	ctx context.Context,
	serviceID, sessionID, code string,
) error {
	if err := identity.Validate(serviceID, "svc"); err != nil {
		return fmt.Errorf("service ID: %w", err)
	}
	if err := identity.Validate(sessionID, "ses"); err != nil {
		return fmt.Errorf("session ID: %w", err)
	}
	if code == "" || len(code) > 64 {
		return errors.New("service session close code must contain 1 to 64 bytes")
	}
	// Fail closed before touching SQLite. If durable fencing is temporarily
	// unavailable, authentication is already impossible in this process and
	// the service-session reaper will retry the terminal write.
	_, _ = repository.serviceSessions.RevokeID(sessionID)
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.serviceTerminalCodes[sessionID] = code
	err := repository.revokeServiceSessionLocked(ctx, serviceID, sessionID, code, repository.now().UTC())
	if err == nil {
		repository.serviceTerminals[sessionID] = struct{}{}
		delete(repository.serviceTerminalCodes, sessionID)
	}
	return err
}

func (repository *ProjectRepository) revokeServiceSessionLocked(
	ctx context.Context,
	serviceID, expectedSessionID, code string,
	now time.Time,
) error {
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck -- commit below makes rollback harmless.
	sessionID, err := repository.fenceCurrentServiceSessionTx(ctx, tx, serviceID, expectedSessionID, code, now)
	if err != nil {
		return err
	}
	if sessionID == "" {
		return nil
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plugin service revocation: %w", err)
	}
	delete(repository.serviceLaunches, sessionID)
	_, _ = repository.serviceSessions.RevokeID(sessionID)
	repository.notifyCommandEventCommitted()
	return nil
}

func (repository *ProjectRepository) fenceCurrentServiceSessionTx(
	ctx context.Context,
	tx *sql.Tx,
	serviceID, expectedSessionID, code string,
	now time.Time,
) (string, error) {
	if serviceID == "" {
		return "", nil
	}
	var sessionID string
	err := tx.QueryRowContext(ctx,
		"SELECT session_id FROM plugin_service_current_sessions WHERE service_id = ?", serviceID,
	).Scan(&sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read current plugin service session: %w", err)
	}
	if expectedSessionID != "" && sessionID != expectedSessionID {
		return "", nil
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_service_current_sessions WHERE service_id = ?", serviceID); err != nil {
		return "", fmt.Errorf("clear current plugin service session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_sessions
SET status = 'revoked', closed_at_us = max(?, last_renewed_at_us, issued_at_us), close_code = ?
WHERE session_id = ? AND status = 'active'`, now.UnixMicro(), code, sessionID); err != nil {
		return "", fmt.Errorf("revoke plugin service session: %w", err)
	}
	var closedAtUS int64
	if err := tx.QueryRowContext(ctx, "SELECT closed_at_us FROM plugin_service_sessions WHERE session_id = ?", sessionID).Scan(&closedAtUS); err != nil {
		return "", fmt.Errorf("read revoked plugin service timestamp: %w", err)
	}
	if err := repository.resolveCommandsForLostServiceSessionTx(ctx, tx, sessionID, time.UnixMicro(closedAtUS).UTC()); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE managed_recovery_authorities SET state='outcome_unknown' WHERE issuing_session_id=? AND state='active'`, sessionID); err != nil {
		return "", fmt.Errorf("fence recovery authorities: %w", err)
	}
	return sessionID, nil
}

func (repository *ProjectRepository) ReapExpiredServiceSessions(ctx context.Context) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	repository.serviceSessions.ReapExpired()
	for _, snapshot := range repository.serviceSessions.Snapshots() {
		if snapshot.Role != session.RoleService || snapshot.Status == session.StatusActive {
			continue
		}
		if _, persisted := repository.serviceTerminals[snapshot.ID]; persisted {
			continue
		}
		code := "session_" + string(snapshot.Status)
		if snapshot.Status == session.StatusExpired {
			code = "lease_expired"
		}
		if pending := repository.serviceTerminalCodes[snapshot.ID]; pending != "" {
			code = pending
		}
		if err := repository.persistServiceTerminalLocked(ctx, snapshot, code); err != nil {
			return err
		}
		repository.serviceTerminals[snapshot.ID] = struct{}{}
		delete(repository.serviceTerminalCodes, snapshot.ID)
	}
	return nil
}

func (repository *ProjectRepository) persistServiceTerminalLocked(ctx context.Context, snapshot session.Session, code string) error {
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_service_current_sessions
WHERE service_id = ? AND session_id = ?`, snapshot.ActingServiceID, snapshot.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_sessions SET
status = ?, last_renewed_at_us = max(?, last_renewed_at_us),
expires_at_us = max(?, expires_at_us),
closed_at_us = max(?, last_renewed_at_us, issued_at_us), close_code = ?
WHERE session_id = ? AND status = 'active'`, snapshot.Status, snapshot.LastRenewedAt.UnixMicro(),
		snapshot.ExpiresAt.UnixMicro(), snapshot.ClosedAt.UnixMicro(), code, snapshot.ID); err != nil {
		return err
	}
	if err := repository.resolveCommandsForLostServiceSessionTx(ctx, tx, snapshot.ID, snapshot.ClosedAt.UTC()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	delete(repository.serviceLaunches, snapshot.ID)
	repository.notifyCommandEventCommitted()
	return nil
}

// ShutdownServiceSessions closes this server's current service sessions with
// the code for the shutdown choice captured when shutdown began.
func (repository *ProjectRepository) ShutdownServiceSessions(ctx context.Context, choice AgentsAfterServerRestart) error {
	code := gracefulStopCode(choice)
	repository.mu.Lock()
	defer repository.mu.Unlock()
	now := repository.now().UTC()
	rows, err := repository.store.DB().QueryContext(ctx, `SELECT c.service_id, c.session_id
FROM plugin_service_current_sessions c
JOIN plugin_service_sessions s ON s.session_id = c.session_id
WHERE s.server_instance_id = ? ORDER BY c.service_id`, repository.serverInstanceID)
	if err != nil {
		return fmt.Errorf("list current plugin service sessions: %w", err)
	}
	type current struct{ serviceID, sessionID string }
	var sessions []current
	for rows.Next() {
		var item current
		if err := rows.Scan(&item.serviceID, &item.sessionID); err != nil {
			rows.Close()
			return err
		}
		sessions = append(sessions, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range sessions {
		if err := repository.revokeServiceSessionLocked(ctx, item.serviceID, item.sessionID, code, now); err != nil {
			return err
		}
	}
	return nil
}

// reconcileServiceSessions closes, at server start, every session a lost
// server left open. Each such row is classified once, by the setting in
// effect at this start; a closed row is never classified again.
func (repository *ProjectRepository) reconcileServiceSessions(ctx context.Context, choice AgentsAfterServerRestart) error {
	code := abruptStopCode(choice)
	now := repository.now().UTC().UnixMicro()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(ctx, "SELECT session_id FROM plugin_service_sessions WHERE status = 'active' ORDER BY session_id")
	if err != nil {
		return fmt.Errorf("list plugin service sessions for reconciliation: %w", err)
	}
	var sessionIDs []string
	for rows.Next() {
		var sessionID string
		if err := rows.Scan(&sessionID); err != nil {
			rows.Close()
			return err
		}
		sessionIDs = append(sessionIDs, sessionID)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, sessionID := range sessionIDs {
		if err := repository.resolveCommandsForLostServiceSessionTx(ctx, tx, sessionID, time.UnixMicro(now).UTC()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_sessions
SET status = 'revoked', closed_at_us = max(?, last_renewed_at_us, issued_at_us), close_code = ?
WHERE status = 'active'`, now, code); err != nil {
		return fmt.Errorf("reconcile plugin service sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_service_current_sessions"); err != nil {
		return fmt.Errorf("clear stale plugin service sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plugin service reconciliation: %w", err)
	}
	return nil
}
