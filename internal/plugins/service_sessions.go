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
	Issued      session.Issued
	PluginID    string
	ServiceID   string
	Permissions []Permission
	ConfigPath  string
	Entrypoint  Entrypoint
	Operations  []Operation
}

// ServiceSession is a secret-free authenticated service projection.
type ServiceSession struct {
	Session            session.Session
	PluginID           string
	ServiceID          string
	EnablementRevision int64
	Permissions        []Permission
}

// IssueServiceSession creates one current process-local service session after
// re-reading the enabled registration and reducing its approval ceiling to the
// current manifest request. It never starts a process.
func (repository *ProjectRepository) IssueServiceSession(ctx context.Context, pluginID string) (ServiceBootstrap, error) {
	if err := validateIdentifier(pluginID, MaxPluginIDBytes); err != nil {
		return ServiceBootstrap{}, fmt.Errorf("plugin ID: %w", err)
	}
	var bootstrap ServiceBootstrap
	err := repository.registry.WithRegistration(ctx, pluginID, func(registration Registration) error {
		repository.mu.Lock()
		defer repository.mu.Unlock()
		if repository.draining {
			return ErrEnablementDraining
		}
		enablement, err := readProjectEnablement(ctx, repository.store.DB(), pluginID)
		if err != nil {
			return err
		}
		manifest, err := loadManifestForEvaluation(registration.ManifestPath)
		if err != nil {
			return ErrServiceNotEnabled
		}
		status := evaluateResolvedManifest(registration, enablement, manifest)
		if !enablement.Enabled || enablement.ComponentKind != ComponentService {
			return ErrServiceNotEnabled
		}
		if status.State != PluginStateInactive {
			switch status.State {
			case PluginStateNeedsAccess, PluginStateIncompatible:
				return ErrEnablementComponentConflict
			default:
				return ErrServiceNotEnabled
			}
		}
		if err := repository.issueServiceSessionLocked(ctx, enablement, status.EffectivePermissions, &bootstrap); err != nil {
			return err
		}
		bootstrap.Entrypoint = Entrypoint{
			Executable: manifest.Entrypoint.Executable,
			Arguments:  append([]string(nil), manifest.Entrypoint.Arguments...),
		}
		bootstrap.Operations = cloneOperations(manifest.Operations)
		return nil
	})
	return bootstrap, err
}

func (repository *ProjectRepository) issueServiceSessionLocked(
	ctx context.Context,
	enablement Enablement,
	permissions []Permission,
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
	_, err = tx.ExecContext(ctx, `INSERT INTO plugin_service_sessions(
session_id, service_id, enablement_revision, server_instance_id, status,
issued_at_us, last_renewed_at_us, expires_at_us
) VALUES(?, ?, ?, ?, 'active', ?, ?, ?)`,
		issued.Session.ID, enablement.ServiceID, enablement.Revision, repository.serverInstanceID,
		issued.Session.IssuedAt.UnixMicro(), issued.Session.LastRenewedAt.UnixMicro(), issued.Session.ExpiresAt.UnixMicro())
	if err != nil {
		return fmt.Errorf("insert plugin service session: %w", err)
	}
	for _, permission := range permissions {
		if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_service_session_permissions(session_id, permission)
VALUES(?, ?)`, issued.Session.ID, permission); err != nil {
			return fmt.Errorf("insert plugin service permission: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plugin_service_current_sessions(service_id, session_id)
VALUES(?, ?)`, enablement.ServiceID, issued.Session.ID); err != nil {
		return fmt.Errorf("set current plugin service session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plugin service session: %w", err)
	}
	committed = true
	repository.notifyCommandEventCommitted()
	*bootstrap = ServiceBootstrap{
		Issued: issued, PluginID: enablement.PluginID, ServiceID: enablement.ServiceID,
		Permissions: append([]Permission{}, permissions...), ConfigPath: enablement.ConfigPath,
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

// AuthenticateService renews and durably fences one service request. An empty
// required permission performs authentication only.
func (repository *ProjectRepository) AuthenticateService(
	ctx context.Context,
	credential session.Credential,
	required Permission,
) (ServiceSession, error) {
	return repository.authenticateService(ctx, credential, required, false)
}

// LookupService validates the current service generation without renewing its
// lease. Long-lived read streams use it so received bytes never become lease
// heartbeat evidence.
func (repository *ProjectRepository) LookupService(
	ctx context.Context,
	credential session.Credential,
	required Permission,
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
	err = repository.store.DB().QueryRowContext(ctx, `SELECT e.plugin_id, e.revision
FROM plugin_service_sessions s
JOIN plugin_service_current_sessions c
  ON c.service_id = s.service_id AND c.session_id = s.session_id
JOIN plugin_enablements e ON e.service_id = s.service_id
WHERE s.session_id = ? AND s.service_id = ? AND s.server_instance_id = ?
  AND s.status = 'active' AND s.expires_at_us > ?
  AND e.enabled = 1 AND e.revision = s.enablement_revision`, snapshot.ID,
		snapshot.ActingServiceID, repository.serverInstanceID, repository.now().UTC().UnixMicro()).
		Scan(&pluginID, &enablementRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceSession{}, ErrServiceSessionFence
	}
	if err != nil {
		return ServiceSession{}, fmt.Errorf("lookup plugin service session: %w", err)
	}
	permissions, err := loadServiceSessionPermissions(ctx, repository.store.DB(), snapshot.ID)
	if err != nil {
		return ServiceSession{}, err
	}
	if required != "" && !permissionPresent(permissions, required) {
		return ServiceSession{}, ErrEnablementForbidden
	}
	return ServiceSession{Session: snapshot, PluginID: pluginID, ServiceID: snapshot.ActingServiceID,
		EnablementRevision: enablementRevision, Permissions: permissions}, nil
}

func (repository *ProjectRepository) authenticateService(
	ctx context.Context,
	credential session.Credential,
	required Permission,
	allowDuringDrain bool,
) (ServiceSession, error) {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	if repository.draining && !allowDuringDrain {
		return ServiceSession{}, ErrEnablementDraining
	}
	snapshot, err := repository.serviceSessions.Authenticate(credential)
	if err != nil {
		return ServiceSession{}, err
	}
	if snapshot.Role != session.RoleService || snapshot.ActingServiceID == "" {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, ErrServiceSessionFence
	}
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, err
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
		return ServiceSession{}, fmt.Errorf("renew plugin service session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, ErrServiceSessionFence
	}
	permissions, err := loadServiceSessionPermissions(ctx, tx, snapshot.ID)
	if err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, err
	}
	var pluginID string
	var enablementRevision int64
	if err := tx.QueryRowContext(ctx,
		"SELECT plugin_id, revision FROM plugin_enablements WHERE service_id = ?", snapshot.ActingServiceID,
	).Scan(&pluginID, &enablementRevision); err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, fmt.Errorf("resolve plugin service identity: %w", err)
	}
	if err := tx.Commit(); err != nil {
		_, _ = repository.serviceSessions.Revoke(credential)
		return ServiceSession{}, fmt.Errorf("commit plugin service renewal: %w", err)
	}
	if required != "" && !permissionPresent(permissions, required) {
		return ServiceSession{}, ErrEnablementForbidden
	}
	return ServiceSession{
		Session: snapshot, PluginID: pluginID, ServiceID: snapshot.ActingServiceID,
		EnablementRevision: enablementRevision, Permissions: permissions,
	}, nil
}

func loadServiceSessionPermissions(ctx context.Context, querier projectEnablementQuerier, sessionID string) ([]Permission, error) {
	rows, err := querier.QueryContext(ctx, `SELECT permission FROM plugin_service_session_permissions
WHERE session_id = ? ORDER BY permission`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("read plugin service permissions: %w", err)
	}
	defer rows.Close()
	permissions := []Permission{}
	for rows.Next() {
		var permission Permission
		if err := rows.Scan(&permission); err != nil {
			return nil, fmt.Errorf("scan plugin service permission: %w", err)
		}
		permissions = append(permissions, permission)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plugin service permissions: %w", err)
	}
	return permissions, nil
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
	repository.notifyCommandEventCommitted()
	return nil
}

func (repository *ProjectRepository) ShutdownServiceSessions(ctx context.Context) error {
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
		if err := repository.revokeServiceSessionLocked(ctx, item.serviceID, item.sessionID, "server_shutdown", now); err != nil {
			return err
		}
	}
	return nil
}

func (repository *ProjectRepository) reconcileServiceSessions(ctx context.Context) error {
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
SET status = 'revoked', closed_at_us = max(?, last_renewed_at_us, issued_at_us), close_code = 'server_restart'
WHERE status = 'active'`, now); err != nil {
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
