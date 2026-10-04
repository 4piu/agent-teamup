// Package store owns the session manager's private durable binding state.
// It deliberately imports no Teamup implementation package.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound        = errors.New("binding not found")
	ErrRevision        = errors.New("binding revision conflict")
	ErrReserved        = errors.New("binding mutation already reserved")
	ErrCommandConflict = errors.New("command replay conflicts with the recorded operation")
	ErrUnsafeState     = errors.New("binding state does not permit the operation")
	ErrAlreadyAcquired = errors.New("binding controller is already acquired")
	ErrIdentity        = errors.New("native conversation is already bound")
	ErrPhase           = errors.New("operation journal phase conflict")
)

type Binding struct {
	ID, OriginCommandID, ProfileID, AdapterID, AdapterVersion                    string
	SubjectNamespace, NativeLocator, MemberID                                    string
	ProfileSnapshot                                                              json.RawMessage
	Revision                                                                     int64
	BindingState, ConversationState, ControllerState, TurnState, AttachmentState string
	AvailabilityCode                                                             string
	RequestedSettings                                                            Settings
	EffectiveSettings                                                            Settings
	AvailabilityRetryAt                                                          *time.Time
	AvailabilitySummary                                                          string
	ActiveCommandID                                                              string
	PauseState, PauseCommandID, PauseToken                                       string
	PauseFenceExpectedRevision, PauseFenceRevision                               int64
	CreatedAt, UpdatedAt                                                         time.Time
	AvailabilityObservedAt                                                       *time.Time
	LastAcquiredAt, LastReleasedAt, LastOnlineAt, LastFailureAt                  *time.Time
	LastFailure                                                                  *Failure
	ControlOwner                                                                 *ControlOwner
	PendingControlClaim                                                          *ControlClaim
	PendingOwnerRelease                                                          *ControlRelease
	DesiredRunning                                                               bool
	DesiredSourceAcquisitionID, ServiceID                                        string
	RecoveryAttemptConsumed                                                      bool
	EnablementRevision, IntentionalStopCount                                     int64
}

type Journal struct {
	CommandID, InputDigest, Operation, BindingID, Phase, CorrelationKey, Terminal, FailureCode, FailureSummary string
	Origin, SourceAcquisitionID, ServiceID                                                                     string
	TargetRevision, ResultingRevision                                                                          int64
	EnablementRevision, IntentionalStopCount                                                                   int64
	HasServiceContext                                                                                          bool
	Result                                                                                                     json.RawMessage
	ReportPending                                                                                              bool
	CreatedAt, UpdatedAt                                                                                       time.Time
}

type Settings struct {
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
	Sandbox         *string `json:"sandbox"`
	AccountContext  *string `json:"account_context"`
	ObservedAt      *string `json:"observed_at"`
}

type Availability struct {
	Code       string  `json:"code"`
	ObservedAt *string `json:"observed_at"`
	RetryAt    *string `json:"retry_at"`
	Summary    *string `json:"summary"`
}

type Timestamps struct {
	CreatedAt      string  `json:"created_at"`
	LastAcquiredAt *string `json:"last_acquired_at"`
	LastReleasedAt *string `json:"last_released_at"`
	LastOnlineAt   *string `json:"last_online_at"`
	LastFailureAt  *string `json:"last_failure_at"`
}

type Failure struct {
	Code       string `json:"code"`
	Summary    string `json:"summary"`
	ObservedAt string `json:"observed_at"`
}
type PublicBinding struct {
	BindingID            string       `json:"binding_id"`
	OriginCommandID      string       `json:"origin_command_id"`
	Revision             int64        `json:"revision"`
	BindingState         string       `json:"binding_state"`
	PauseState           string       `json:"pause_state"`
	ProfileID            string       `json:"profile_id"`
	MemberID             *string      `json:"member_id"`
	AdapterID            string       `json:"adapter_id"`
	AdapterVersion       string       `json:"adapter_version"`
	SubjectNamespace     string       `json:"subject_namespace"`
	NativeConversationID *string      `json:"native_conversation_id"`
	RequestedSettings    Settings     `json:"requested_settings"`
	EffectiveSettings    Settings     `json:"effective_settings"`
	ConversationState    string       `json:"conversation_state"`
	ControllerState      string       `json:"controller_state"`
	TurnState            string       `json:"turn_state"`
	AttachmentState      string       `json:"attachment_state"`
	Availability         Availability `json:"availability"`
	Timestamps           Timestamps   `json:"timestamps"`
	LastFailure          *Failure     `json:"last_failure"`
}

func (b Binding) Projection() PublicBinding {
	var member, ref *string
	if b.MemberID != "" {
		member = &b.MemberID
	}
	if b.NativeLocator != "" {
		v := b.NativeLocator
		ref = &v
	}
	created := b.CreatedAt.Format(time.RFC3339Nano)
	return PublicBinding{BindingID: b.ID, OriginCommandID: b.OriginCommandID, Revision: b.Revision, BindingState: b.BindingState, PauseState: b.PauseState, ProfileID: b.ProfileID, MemberID: member, AdapterID: b.AdapterID, AdapterVersion: b.AdapterVersion, SubjectNamespace: b.SubjectNamespace, NativeConversationID: ref, RequestedSettings: b.RequestedSettings, EffectiveSettings: b.EffectiveSettings, ConversationState: b.ConversationState, ControllerState: b.ControllerState, TurnState: b.TurnState, AttachmentState: b.AttachmentState, Availability: Availability{Code: b.AvailabilityCode, ObservedAt: formatOptionalTime(b.AvailabilityObservedAt), RetryAt: formatOptionalTime(b.AvailabilityRetryAt), Summary: stringPointer(b.AvailabilitySummary)}, Timestamps: Timestamps{CreatedAt: created, LastAcquiredAt: formatOptionalTime(b.LastAcquiredAt), LastReleasedAt: formatOptionalTime(b.LastReleasedAt), LastOnlineAt: formatOptionalTime(b.LastOnlineAt), LastFailureAt: formatOptionalTime(b.LastFailureAt)}, LastFailure: b.LastFailure}
}
func stringPointer(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
func formatOptionalTime(v *time.Time) *string {
	if v == nil {
		return nil
	}
	value := v.Format(time.RFC3339Nano)
	return &value
}

type SpawnRequest struct {
	CommandID, InputDigest, ProfileID, AdapterID, AdapterVersion, SubjectNamespace string
	ProfileSnapshot                                                                json.RawMessage
	ServiceContext                                                                 *ServiceContext
}

// EnrollRequest contains the fully resolved, plugin-private native identity
// and the profile snapshot after its native model, effort, and current account
// context have been adopted. The exact locator is projected only through
// authorized manager operations; it is an identity, not an authentication secret.
type EnrollRequest struct {
	CommandID, InputDigest, ProfileID, AdapterID, AdapterVersion, SubjectNamespace string
	ProfileSnapshot                                                                json.RawMessage
	NativeLocator                                                                  string
	RequestedSettings                                                              Settings
	ServiceContext                                                                 *ServiceContext
}

type MutationRequest struct {
	// ReleaseIdleObserved is trusted current native evidence, never a caller
	// argument. It permits only an explicitly retried incomplete drain to
	// reserve against its stale turn projection while keeping the same revision.
	ReleaseIdleObserved                          bool
	CommandID, InputDigest, BindingID, Operation string
	Origin, SourceAcquisitionID                  string
	ExpectedRevision                             int64
	TargetSettings                               *Settings
	ServiceContext                               *ServiceContext
}

type ServiceContext struct {
	ServiceID            string
	EnablementRevision   int64
	IntentionalStopCount int64
}

const (
	JournalOriginCoreCommand     = "core_command"
	JournalOriginManagerRecovery = "manager_recovery"
)

type Patch struct {
	BindingState, ConversationState, ControllerState, TurnState, AttachmentState, AvailabilityCode *string
	NativeLocator, MemberID                                                                        *string
	RequestedSettings                                                                              *Settings
	EffectiveSettings                                                                              *Settings
	ClearNativeLocator                                                                             bool
	ClearEffectiveSettings                                                                         bool
	ConfigureControllerAbsent                                                                      bool
	AvailabilityRetryAt                                                                            *string
	AvailabilitySummary                                                                            *string
	Result                                                                                         json.RawMessage
	FailureCode, FailureSummary                                                                    string
	RecoveredControllerAbsent                                                                      bool
}

type Evidence string

const (
	EvidenceNoEffect Evidence = "definite_no_effect"
	EvidenceSuccess  Evidence = "known_success"
	EvidenceUnknown  Evidence = "unknown"
)

type ControllerAbsenceEvidence string

const EvidenceOwnedProcessAbsent ControllerAbsenceEvidence = "owned_process_absent"

type Store struct {
	db        *sql.DB
	projectID string
	// Optional test barrier after a terminal receipt commits and before its
	// transaction snapshot is returned to the caller.
	afterReceiptCommit func(string)
}

const maximumProfileSnapshot = 64 << 10

var (
	digestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	projectIDPattern = regexp.MustCompile(`^prj_[0-9a-hjkmnp-tv-z]{26}$`)
	commandIDPattern = regexp.MustCompile(`^cmd_[A-Za-z0-9_-]{1,128}$`)
	profileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)
	tokenPattern     = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	namespacePattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`)
	accountPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func Open(ctx context.Context, path, projectID string) (*Store, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !projectIDPattern.MatchString(projectID) {
		return nil, errors.New("absolute state path and project ID are required")
	}
	parent := filepath.Dir(path)
	if err := validatePrivateDirectory(parent); err != nil {
		return nil, err
	}
	if err := prepareDatabaseFile(path); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: path}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var existingVersion int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&existingVersion); err != nil {
		db.Close()
		return nil, err
	}
	if existingVersion != 0 && existingVersion != 9 {
		db.Close()
		return nil, errors.New("state database schema is incompatible with this manager")
	}
	if _, err = db.ExecContext(ctx, `PRAGMA foreign_keys=ON; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, projectID: projectID}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func validatePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 || info.Mode().Perm()&0o200 == 0 {
		return errors.New("state directory must be private, owned, writable, and not a symlink")
	}
	return nil
}

func prepareDatabaseFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		file, e := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if e != nil {
			return e
		}
		return file.Close()
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return errors.New("state database must be an owner-only regular file")
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS manager_meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), project_id TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS bindings (
 id TEXT PRIMARY KEY, origin_command_id TEXT NOT NULL UNIQUE, profile_id TEXT NOT NULL, adapter_id TEXT NOT NULL,
 adapter_version TEXT NOT NULL, subject_namespace TEXT NOT NULL, native_locator TEXT, member_id TEXT,
 profile_snapshot BLOB NOT NULL, revision INTEGER NOT NULL CHECK(revision>0),
	 control_owner BLOB, pending_control_claim BLOB, pending_owner_release BLOB,
	 desired_running INTEGER NOT NULL DEFAULT 0 CHECK(desired_running IN (0,1)),
	 desired_source_acquisition_id TEXT, recovery_attempt_consumed INTEGER NOT NULL DEFAULT 0 CHECK(recovery_attempt_consumed IN (0,1)),
	 service_id TEXT, enablement_revision INTEGER NOT NULL DEFAULT 0, intentional_stop_count INTEGER NOT NULL DEFAULT 0,
 pause_state TEXT NOT NULL DEFAULT 'none', pause_command_id TEXT, pause_token TEXT,
 pause_fence_expected_revision INTEGER NOT NULL DEFAULT -1, pause_fence_revision INTEGER NOT NULL DEFAULT 0,
 binding_state TEXT NOT NULL, conversation_state TEXT NOT NULL, controller_state TEXT NOT NULL,
 turn_state TEXT NOT NULL, attachment_state TEXT NOT NULL, availability_code TEXT NOT NULL,
 availability_observed_at TEXT, availability_retry_at TEXT, availability_summary TEXT,
 effective_model TEXT, effective_reasoning_effort TEXT, effective_sandbox TEXT,
 effective_account_context TEXT, effective_settings_observed_at TEXT,
	 requested_model TEXT, requested_reasoning_effort TEXT, requested_sandbox TEXT,
	 requested_account_context TEXT,
 active_command_id TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 last_acquired_at TEXT,last_released_at TEXT,last_online_at TEXT,last_failure_at TEXT,
 last_failure_code TEXT,last_failure_summary TEXT);
CREATE UNIQUE INDEX IF NOT EXISTS bindings_native_identity ON bindings(adapter_id,subject_namespace,native_locator) WHERE native_locator IS NOT NULL;
CREATE TABLE IF NOT EXISTS journals (
 command_id TEXT PRIMARY KEY, input_digest TEXT NOT NULL, operation TEXT NOT NULL, binding_id TEXT NOT NULL REFERENCES bindings(id),
 target_revision INTEGER NOT NULL, phase TEXT NOT NULL, correlation_key TEXT, terminal TEXT NOT NULL DEFAULT '', result BLOB,
 failure_code TEXT NOT NULL DEFAULT '', failure_summary TEXT NOT NULL DEFAULT '', resulting_revision INTEGER NOT NULL DEFAULT 0,
	 report_pending INTEGER NOT NULL DEFAULT 0 CHECK(report_pending IN (0,1)),
	 origin TEXT NOT NULL DEFAULT 'core_command' CHECK(origin IN ('core_command','manager_recovery')),
	 source_acquisition_id TEXT, service_id TEXT, enablement_revision INTEGER NOT NULL DEFAULT 0,
	 intentional_stop_count INTEGER NOT NULL DEFAULT 0, has_service_context INTEGER NOT NULL DEFAULT 0 CHECK(has_service_context IN (0,1)),
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS native_processes (
 binding_id TEXT PRIMARY KEY REFERENCES bindings(id), command_id TEXT NOT NULL REFERENCES journals(command_id),
 acquisition_id TEXT NOT NULL, identity BLOB NOT NULL, exited INTEGER NOT NULL DEFAULT 0 CHECK(exited IN (0,1)));
CREATE INDEX IF NOT EXISTS bindings_created ON bindings(created_at,id);`
	var version int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version != 0 && version != 9 {
		return errors.New("state database schema is incompatible with this manager")
	}
	if version == 0 {
		var tables int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables); err != nil {
			return err
		}
		if tables != 0 {
			return errors.New("unversioned state database is not empty")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	if version == 0 {
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version=9`); err != nil {
			return err
		}
	}
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM manager_meta WHERE singleton=1`).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO manager_meta(singleton,project_id) VALUES(1,?)`, s.projectID)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if existing != s.projectID {
		return errors.New("state database belongs to another project")
	}
	return tx.Commit()
}

func (s *Store) CreateSpawn(ctx context.Context, request SpawnRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := validateSpawn(request); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	requested, err := requestedFromProfile(request.ProfileSnapshot)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if journal, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if journal.InputDigest != request.InputDigest || journal.Operation != "worker.spawn" {
			return Binding{}, journal, false, ErrCommandConflict
		}
		binding, err := getBindingTx(ctx, tx, journal.BindingID)
		if err == nil && binding.OriginCommandID != request.CommandID {
			return Binding{}, journal, false, ErrCommandConflict
		}
		return binding, journal, true, err
	}
	id, err := newBindingID()
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,profile_snapshot,requested_model,requested_reasoning_effort,requested_sandbox,requested_account_context,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,availability_observed_at,active_command_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,1,'creating','unknown','starting','unknown','pending','unverified',?,?,?,?)`, id, request.CommandID, request.ProfileID, request.AdapterID, request.AdapterVersion, request.SubjectNamespace, []byte(request.ProfileSnapshot), nullableSetting(requested.Model), nullableSetting(requested.ReasoningEffort), nullableSetting(requested.Sandbox), nullableSetting(requested.AccountContext), stamp, request.CommandID, stamp, stamp)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at) VALUES(?,?, 'worker.spawn',?,0,'reserved','core_command',?,?,?,?,?,?)`, request.CommandID, request.InputDigest, id, serviceID, enablementRevision, intentionalStopCount, hasContext, stamp, stamp)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	b, _ := s.Get(ctx, id)
	j, _, _ := s.Journal(ctx, request.CommandID)
	return b, j, false, nil
}

// CreateEnroll atomically reserves an exact native conversation and records
// the enrollment journal before any resume effect. The native-identity unique
// index makes distinct concurrent commands race-safe; only the transaction
// that owns the binding may proceed to the provider.
func (s *Store) CreateEnroll(ctx context.Context, request EnrollRequest) (Binding, Journal, bool, error) {
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err := validateEnroll(request); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if journal, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if journal.InputDigest != request.InputDigest || journal.Operation != "worker.enroll" {
			return Binding{}, journal, false, ErrCommandConflict
		}
		binding, bindingErr := getBindingTx(ctx, tx, journal.BindingID)
		if bindingErr != nil {
			return Binding{}, journal, false, bindingErr
		}
		if !enrollMatchesBinding(request, binding) &&
			!(journal.Terminal == "failed" && binding.NativeLocator == "" && enrollMatchesBindingWithoutLocator(request, binding)) {
			return Binding{}, journal, false, ErrCommandConflict
		}
		return binding, journal, true, nil
	}
	id, err := newBindingID()
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO bindings(id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,native_locator,profile_snapshot,requested_model,requested_reasoning_effort,requested_sandbox,requested_account_context,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,availability_observed_at,active_command_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,1,'creating','unknown','starting','unknown','pending','unverified',?,?,?,?)`, id, request.CommandID, request.ProfileID, request.AdapterID, request.AdapterVersion, request.SubjectNamespace, request.NativeLocator, []byte(request.ProfileSnapshot), nullableSetting(request.RequestedSettings.Model), nullableSetting(request.RequestedSettings.ReasoningEffort), nullableSetting(request.RequestedSettings.Sandbox), nullableSetting(request.RequestedSettings.AccountContext), stamp, request.CommandID, stamp, stamp)
	if isUnique(err) {
		return Binding{}, Journal{}, false, ErrIdentity
	}
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at) VALUES(?,?, 'worker.enroll',?,0,'reserved','core_command',?,?,?,?,?,?)`, request.CommandID, request.InputDigest, id, serviceID, enablementRevision, intentionalStopCount, hasContext, stamp, stamp)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	binding, err := s.Get(ctx, id)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	journal, found, err := s.Journal(ctx, request.CommandID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if !found {
		return Binding{}, Journal{}, false, ErrNotFound
	}
	return binding, journal, false, nil
}

func (s *Store) Reserve(ctx context.Context, request MutationRequest) (Binding, Journal, bool, error) {
	if request.Origin == "" {
		request.Origin = JournalOriginCoreCommand
	}
	if err := validateCommand(request.CommandID, request.InputDigest); err != nil {
		return Binding{}, Journal{}, false, err
	}
	if request.Operation != "controller.acquire" && request.Operation != "controller.release" && request.Operation != "worker.configure" {
		return Binding{}, Journal{}, false, errors.New("unsupported mutation")
	}
	if request.Origin != JournalOriginCoreCommand && request.Origin != JournalOriginManagerRecovery {
		return Binding{}, Journal{}, false, errors.New("invalid journal origin")
	}
	if request.ServiceContext != nil && validateServiceContext(*request.ServiceContext) != nil {
		return Binding{}, Journal{}, false, errors.New("invalid service context")
	}
	if request.Origin == JournalOriginManagerRecovery {
		if request.Operation != "controller.acquire" || request.ServiceContext == nil || !validText(request.SourceAcquisitionID, 256) {
			return Binding{}, Journal{}, false, errors.New("automatic recovery requires an exact source and service context")
		}
	} else if request.SourceAcquisitionID != "" {
		return Binding{}, Journal{}, false, errors.New("source acquisition is valid only for automatic recovery")
	}
	if len(request.BindingID) > 128 || request.ExpectedRevision < 1 {
		return Binding{}, Journal{}, false, errors.New("invalid binding target")
	}
	if request.Operation == "worker.configure" {
		if request.TargetSettings == nil || validateRequestedSettings(*request.TargetSettings) != nil {
			return Binding{}, Journal{}, false, errors.New("valid configure target is required")
		}
	} else if request.TargetSettings != nil {
		return Binding{}, Journal{}, false, errors.New("settings target is valid only for configure")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	defer tx.Rollback()
	if j, found, err := getJournalTx(ctx, tx, request.CommandID); err != nil {
		return Binding{}, Journal{}, false, err
	} else if found {
		if j.InputDigest != request.InputDigest || j.Operation != request.Operation || j.BindingID != request.BindingID || j.TargetRevision != request.ExpectedRevision || j.Origin != request.Origin || j.SourceAcquisitionID != request.SourceAcquisitionID {
			return Binding{}, j, false, ErrCommandConflict
		}
		b, e := getBindingTx(ctx, tx, j.BindingID)
		return b, j, true, e
	}
	b, err := getBindingTx(ctx, tx, request.BindingID)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if b.Revision != request.ExpectedRevision {
		return Binding{}, Journal{}, false, ErrRevision
	}
	if b.ActiveCommandID != "" {
		return Binding{}, Journal{}, false, ErrReserved
	}
	if request.Origin == JournalOriginManagerRecovery {
		if err := recoveryEligibleTx(ctx, tx, b, request); err != nil {
			return Binding{}, Journal{}, false, err
		}
	}
	resuming := request.Operation == "controller.acquire" && b.PauseState == "paused"
	if b.PauseState != "none" && !resuming {
		return Binding{}, Journal{}, false, ErrUnsafeState
	}
	if request.Operation == "controller.release" && b.ControllerState == "none" && b.TurnState == "idle" {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		result, marshalErr := json.Marshal(b.Projection())
		if marshalErr != nil {
			return Binding{}, Journal{}, false, marshalErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE bindings SET desired_running=0,recovery_attempt_consumed=0 WHERE id=?`, b.ID); err != nil {
			return Binding{}, Journal{}, false, err
		}
		serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
		_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,terminal,result,resulting_revision,report_pending,origin,source_acquisition_id,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at) VALUES(?,?,?,?,?,'terminal','succeeded',?,?,1,?,?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, request.Operation, b.ID, b.Revision, result, b.Revision, request.Origin, request.SourceAcquisitionID, serviceID, enablementRevision, intentionalStopCount, hasContext, now, now)
		if err != nil {
			return Binding{}, Journal{}, false, err
		}
		if err = tx.Commit(); err != nil {
			return Binding{}, Journal{}, false, err
		}
		j, _, _ := s.Journal(ctx, request.CommandID)
		return b, j, false, nil
	}
	checked := b
	if request.ReleaseIdleObserved && request.Operation == "controller.release" && b.LastFailure != nil && b.LastFailure.Code == "delivery_drain_incomplete" {
		checked.TurnState = "idle"
	}
	if err := safeFor(request.Operation, checked); err != nil {
		return Binding{}, Journal{}, false, err
	}
	controller := "starting"
	if request.Operation == "controller.release" {
		controller = "stopping"
	} else if request.Operation == "worker.configure" {
		controller = b.ControllerState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	next := b.Revision + 1
	pauseState := b.PauseState
	if resuming {
		pauseState = "resuming"
	}
	desiredRunning := b.DesiredRunning
	recoveryConsumed := b.RecoveryAttemptConsumed
	if request.Operation == "controller.release" {
		desiredRunning, recoveryConsumed = false, false
	}
	if request.Origin == JournalOriginManagerRecovery {
		recoveryConsumed = true
	}
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=?,controller_state=?,pause_state=?,active_command_id=?,desired_running=?,recovery_attempt_consumed=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL`, next, controller, pauseState, request.CommandID, desiredRunning, recoveryConsumed, now, b.ID, b.Revision)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return Binding{}, Journal{}, false, ErrRevision
	}
	serviceID, enablementRevision, intentionalStopCount, hasContext := serviceContextValues(request.ServiceContext)
	_, err = tx.ExecContext(ctx, `INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,origin,source_acquisition_id,service_id,enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at) VALUES(?,?,?,?,?,'reserved',?,?,?,?,?,?,?,?)`, request.CommandID, request.InputDigest, request.Operation, b.ID, b.Revision, request.Origin, request.SourceAcquisitionID, serviceID, enablementRevision, intentionalStopCount, hasContext, now, now)
	if err != nil {
		return Binding{}, Journal{}, false, err
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, Journal{}, false, err
	}
	nb, _ := s.Get(ctx, b.ID)
	j, _, _ := s.Journal(ctx, request.CommandID)
	return nb, j, false, nil
}

func safeFor(operation string, b Binding) error {
	if b.PauseState != "none" && !(operation == "controller.acquire" && b.PauseState == "paused") {
		return ErrUnsafeState
	}
	if b.ConversationState == "unknown" || b.ControllerState == "unknown" || b.TurnState == "unknown" {
		return ErrUnsafeState
	}
	if operation == "controller.acquire" {
		if b.ControllerState == "ready" {
			return ErrAlreadyAcquired
		}
		if b.NativeLocator == "" || b.MemberID == "" || b.BindingState != "managed" || b.ControllerState != "none" || b.TurnState != "idle" || (b.ConversationState != "available" && b.ConversationState != "unavailable") {
			return ErrUnsafeState
		}
	}
	if operation == "controller.release" {
		if b.ControllerState != "ready" || b.TurnState != "idle" {
			return ErrUnsafeState
		}
	}
	if operation == "worker.configure" {
		if b.NativeLocator == "" || b.MemberID == "" || b.BindingState != "managed" || b.ConversationState != "available" || b.ControllerState != "ready" || (b.TurnState != "idle" && b.TurnState != "working") {
			return ErrUnsafeState
		}
	}
	return nil
}

func (s *Store) SetNativeIdentity(ctx context.Context, commandID, namespace, locator string) error {
	if !namespacePattern.MatchString(namespace) || !validText(locator, 4096) {
		return errors.New("native identity is required")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	j, found, e := getJournalTx(ctx, tx, commandID)
	if e != nil {
		return e
	}
	if !found {
		return ErrNotFound
	}
	if j.Operation != "worker.spawn" || j.Terminal != "" {
		return ErrPhase
	}
	b, e := getBindingTx(ctx, tx, j.BindingID)
	if e != nil {
		return e
	}
	if b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if b.SubjectNamespace != namespace {
		return ErrIdentity
	}
	if b.NativeLocator != "" {
		if b.NativeLocator != locator || b.SubjectNamespace != namespace {
			return ErrIdentity
		}
		if j.Phase != "reserved" {
			return nil
		}
		return ErrPhase
	}
	if j.Phase != "thread_start_requested" {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, e := tx.ExecContext(ctx, `UPDATE bindings SET native_locator=?,revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND native_locator IS NULL`, locator, now, b.ID, commandID)
	if isUnique(e) {
		return ErrIdentity
	}
	if e != nil {
		return e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, e = tx.ExecContext(ctx, `UPDATE journals SET phase='native_identity_recorded',resulting_revision=?,updated_at=? WHERE command_id=? AND phase='thread_start_requested' AND terminal=''`, b.Revision+1, now, commandID)
	if e != nil {
		return e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	return tx.Commit()
}

func (s *Store) Advance(ctx context.Context, commandID, expectedPhase, nextPhase string) error {
	if expectedPhase == "" || nextPhase == "" || expectedPhase == nextPhase || len(expectedPhase) > 64 || len(nextPhase) > 64 {
		return errors.New("phase required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if j.Terminal != "" || b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if j.Phase != expectedPhase {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE journals SET phase=?,resulting_revision=?,updated_at=? WHERE command_id=? AND phase=? AND terminal=''`, nextPhase, b.Revision+1, now, commandID, expectedPhase)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND revision=?`, now, b.ID, commandID, b.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrReserved
	}
	return tx.Commit()
}

// RecordCorrelation durably records the unique native request correlation
// before the associated effect may be submitted. Replaying the same key is a
// no-op; replacing it would make crash reconciliation ambiguous and fails.
func (s *Store) RecordCorrelation(ctx context.Context, commandID, expectedPhase, nextPhase, key string) error {
	if expectedPhase == "" || nextPhase == "" || expectedPhase == nextPhase || !validText(key, 256) {
		return errors.New("valid phases and correlation key are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if j.Operation != "worker.spawn" && j.Operation != "worker.enroll" && j.Operation != "controller.acquire" {
		return ErrPhase
	}
	if j.Terminal != "" {
		return ErrReserved
	}
	b, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if b.ActiveCommandID != commandID {
		return ErrReserved
	}
	if j.CorrelationKey != "" {
		if j.CorrelationKey == key {
			return nil
		}
		return ErrCommandConflict
	}
	if j.Phase != expectedPhase {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE journals SET phase=?,correlation_key=?,resulting_revision=?,updated_at=? WHERE command_id=? AND phase=? AND correlation_key IS NULL AND terminal=''`, nextPhase, key, b.Revision+1, now, commandID, expectedPhase)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,updated_at=? WHERE id=? AND active_command_id=? AND revision=?`, now, b.ID, commandID, b.Revision)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrReserved
	}
	return tx.Commit()
}

// RecordMemberEvidence persists the exact connector correlation as soon as it
// is observed, before later native durability checks. This gives restart
// reconciliation the stable member needed to prove a completed partial spawn
// or enrollment.
func (s *Store) RecordMemberEvidence(ctx context.Context, commandID, memberID string) error {
	if !validText(memberID, 132) {
		return errors.New("valid member ID is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	j, found, err := getJournalTx(ctx, tx, commandID)
	if err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if (j.Operation != "worker.spawn" && j.Operation != "worker.enroll") || j.Terminal != "" {
		return ErrPhase
	}
	binding, err := getBindingTx(ctx, tx, j.BindingID)
	if err != nil {
		return err
	}
	if binding.ActiveCommandID != commandID {
		return ErrReserved
	}
	if binding.MemberID != "" {
		if binding.MemberID == memberID && j.Phase == "attachment_observed" {
			return nil
		}
		if binding.MemberID != memberID || binding.ControlOwner == nil || binding.ControlOwner.ControlMode != "managed" {
			return ErrIdentity
		}
	}
	if j.Phase != "onboarding_requested" {
		return ErrPhase
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET member_id=?,revision=revision+1,attachment_state='online',updated_at=? WHERE id=? AND revision=? AND active_command_id=? AND (member_id IS NULL OR member_id=?)`, memberID, now, binding.ID, binding.Revision, commandID, memberID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	result, err = tx.ExecContext(ctx, `UPDATE journals SET phase='attachment_observed',resulting_revision=?,updated_at=? WHERE command_id=? AND phase='onboarding_requested' AND terminal=''`, binding.Revision+1, now, commandID)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return ErrPhase
	}
	return tx.Commit()
}

func (s *Store) Complete(ctx context.Context, commandID, terminal string, patch Patch) (Binding, error) {
	if terminal != "succeeded" && terminal != "failed" && terminal != "outcome_unknown" {
		return Binding{}, errors.New("invalid terminal")
	}
	if err := validatePatch(patch); err != nil {
		return Binding{}, err
	}
	if patch.NativeLocator != nil {
		return Binding{}, ErrIdentity
	}
	if terminal != "succeeded" {
		if patch.FailureCode == "" {
			patch.FailureCode = terminal
		}
		if patch.FailureSummary == "" {
			patch.FailureSummary = "manager operation did not establish success"
		}
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return Binding{}, e
	}
	defer tx.Rollback()
	j, found, e := getJournalTx(ctx, tx, commandID)
	if e != nil {
		return Binding{}, e
	}
	if !found {
		return Binding{}, ErrNotFound
	}
	b, e := getBindingTx(ctx, tx, j.BindingID)
	if e != nil {
		return Binding{}, e
	}
	if j.Terminal != "" {
		if j.Terminal == terminal && j.FailureCode == patch.FailureCode && j.FailureSummary == patch.FailureSummary && jsonEquivalent(j.Result, patch.Result) && patchMatchesBinding(patch, b) {
			return b, nil
		}
		return Binding{}, ErrCommandConflict
	}
	if patch.RecoveredControllerAbsent && (terminal != "succeeded" || (j.Operation != "worker.spawn" && j.Operation != "worker.enroll")) {
		return Binding{}, errors.New("recovered controller absence is valid only for successful worker-creation reconciliation")
	}
	if patch.ConfigureControllerAbsent && (terminal != "outcome_unknown" || j.Operation != "worker.configure") {
		return Binding{}, errors.New("configure controller absence is valid only for uncertain configure")
	}
	if patch.ClearEffectiveSettings && (terminal != "outcome_unknown" || j.Operation != "worker.configure") {
		return Binding{}, errors.New("effective settings may be cleared only for uncertain configure")
	}
	if patch.ClearNativeLocator && (terminal != "failed" || j.Operation != "worker.enroll" || b.MemberID != "" || j.CorrelationKey != "" || (j.Phase != "reserved" && j.Phase != "resume_requested")) {
		return Binding{}, errors.New("native identity may be released only after definite pre-effect enrollment failure")
	}
	if b.ActiveCommandID != commandID {
		return Binding{}, ErrReserved
	}
	if patch.MemberID != nil && (*patch.MemberID == "" || (b.MemberID != "" && b.MemberID != *patch.MemberID)) {
		return Binding{}, ErrIdentity
	}
	if terminal == "succeeded" {
		if err := validateSuccessPatch(j.Operation, patch); err != nil {
			return Binding{}, err
		}
	}
	pausedAcquire := j.Operation == "controller.acquire" && b.PauseState == "resuming"
	applyPatch(&b, patch)
	if terminal == "succeeded" {
		switch j.Operation {
		case "worker.spawn", "worker.enroll":
			b.BindingState = "managed"
			b.ConversationState = "available"
			b.TurnState = "idle"
			if patch.RecoveredControllerAbsent {
				b.ControllerState = "none"
				b.AttachmentState = "unknown"
			} else {
				b.ControllerState = "ready"
				b.AttachmentState = "online"
			}
			b.AvailabilityCode = "ready"
		case "controller.acquire":
			b.BindingState = "managed"
			b.ConversationState = "available"
			b.ControllerState = "ready"
			b.TurnState = "idle"
			b.AttachmentState = "online"
			b.AvailabilityCode = "ready"
		case "controller.release":
			b.ControllerState = "none"
			b.TurnState = "idle"
			b.AttachmentState = "unknown"
		}
	}
	if terminal == "succeeded" && j.HasServiceContext && !patch.RecoveredControllerAbsent && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll" || (j.Operation == "controller.acquire" && !pausedAcquire)) {
		b.DesiredRunning = true
		b.DesiredSourceAcquisitionID = AcquisitionID(j)
		b.RecoveryAttemptConsumed = false
		b.ServiceID = j.ServiceID
		b.EnablementRevision = j.EnablementRevision
		b.IntentionalStopCount = j.IntentionalStopCount
	}
	if terminal == "outcome_unknown" {
		if j.Operation == "controller.acquire" && b.PauseState == "resuming" {
			b.PauseState = "error"
		}
		if j.Operation == "worker.configure" && patch.ConfigureControllerAbsent {
			b.ControllerState = "none"
			b.TurnState = "idle"
			b.AttachmentState = "unknown"
		} else {
			b.ControllerState = "unknown"
			b.TurnState = "unknown"
			b.AttachmentState = "unknown"
		}
		b.AvailabilityCode = "unknown"
	}
	if terminal == "failed" && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll") {
		b.BindingState = "failed"
		b.ControllerState = "none"
		b.AttachmentState = "unknown"
	} else if terminal == "failed" && j.Operation == "controller.acquire" {
		b.ControllerState = "none"
		if b.PauseState == "resuming" {
			b.PauseState = "paused"
		}
	} else if terminal == "failed" && j.Operation == "controller.release" {
		b.ControllerState = "ready"
	}
	if terminal == "succeeded" {
		if err := validateSuccess(j.Operation, b, patch.RecoveredControllerAbsent); err != nil {
			return Binding{}, err
		}
	}
	b.Revision++
	nowTime := time.Now().UTC()
	now := nowTime.Format(time.RFC3339Nano)
	lastAcquired, lastReleased, lastOnline := nullableTime(b.LastAcquiredAt), nullableTime(b.LastReleasedAt), nullableTime(b.LastOnlineAt)
	if terminal == "succeeded" && (j.Operation == "worker.spawn" || j.Operation == "worker.enroll" || j.Operation == "controller.acquire") {
		lastAcquired = now
		lastOnline = now
		b.LastAcquiredAt = &nowTime
		b.LastOnlineAt = &nowTime
	}
	if terminal == "succeeded" && j.Operation == "controller.release" {
		lastReleased = now
		b.LastReleasedAt = &nowTime
	}
	lastFailure, failureCode, failureSummary := nullableTime(b.LastFailureAt), nullableString(b.LastFailure), nullableFailureSummary(b.LastFailure)
	if terminal != "succeeded" {
		lastFailure = now
		failureCode = patch.FailureCode
		failureSummary = patch.FailureSummary
		b.LastFailureAt = &nowTime
		b.LastFailure = &Failure{Code: patch.FailureCode, Summary: patch.FailureSummary, ObservedAt: now}
	}
	effectiveObservedAt := nullableSetting(b.EffectiveSettings.ObservedAt)
	b.UpdatedAt = nowTime
	availabilityObservedAt := now
	configurePreservesAvailability := j.Operation == "worker.configure" && terminal != "outcome_unknown" &&
		patch.AvailabilityCode == nil && patch.AvailabilityRetryAt == nil && patch.AvailabilitySummary == nil
	if configurePreservesAvailability {
		availabilityObservedAt = nullableTime(b.AvailabilityObservedAt)
	} else {
		b.AvailabilityObservedAt = &nowTime
	}
	if terminal == "succeeded" && len(patch.Result) == 0 {
		patch.Result, e = json.Marshal(b.Projection())
		if e != nil {
			return Binding{}, e
		}
	}
	result, e := tx.ExecContext(ctx, `UPDATE bindings SET native_locator=NULLIF(?,''),member_id=NULLIF(?,''),revision=?,binding_state=?,conversation_state=?,controller_state=?,turn_state=?,attachment_state=?,pause_state=?,availability_code=?,availability_observed_at=NULLIF(?,''),availability_retry_at=NULLIF(?,''),availability_summary=NULLIF(?,''),requested_model=NULLIF(?,''),requested_reasoning_effort=NULLIF(?,''),requested_sandbox=NULLIF(?,''),requested_account_context=NULLIF(?,''),effective_model=NULLIF(?,''),effective_reasoning_effort=NULLIF(?,''),effective_sandbox=NULLIF(?,''),effective_account_context=NULLIF(?,''),effective_settings_observed_at=NULLIF(?,''),active_command_id=NULL,desired_running=?,desired_source_acquisition_id=NULLIF(?,''),recovery_attempt_consumed=?,service_id=NULLIF(?,''),enablement_revision=?,intentional_stop_count=?,updated_at=?,last_acquired_at=NULLIF(?,''),last_released_at=NULLIF(?,''),last_online_at=NULLIF(?,''),last_failure_at=NULLIF(?,''),last_failure_code=NULLIF(?,''),last_failure_summary=NULLIF(?,'') WHERE id=? AND active_command_id=?`, b.NativeLocator, b.MemberID, b.Revision, b.BindingState, b.ConversationState, b.ControllerState, b.TurnState, b.AttachmentState, b.PauseState, b.AvailabilityCode, availabilityObservedAt, nullableTime(b.AvailabilityRetryAt), b.AvailabilitySummary, nullableSetting(b.RequestedSettings.Model), nullableSetting(b.RequestedSettings.ReasoningEffort), nullableSetting(b.RequestedSettings.Sandbox), nullableSetting(b.RequestedSettings.AccountContext), nullableSetting(b.EffectiveSettings.Model), nullableSetting(b.EffectiveSettings.ReasoningEffort), nullableSetting(b.EffectiveSettings.Sandbox), nullableSetting(b.EffectiveSettings.AccountContext), effectiveObservedAt, b.DesiredRunning, b.DesiredSourceAcquisitionID, b.RecoveryAttemptConsumed, b.ServiceID, b.EnablementRevision, b.IntentionalStopCount, now, lastAcquired, lastReleased, lastOnline, lastFailure, failureCode, failureSummary, b.ID, commandID)
	if isUnique(e) {
		return Binding{}, ErrIdentity
	}
	if e != nil {
		return Binding{}, e
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrReserved
	}
	reportPending := j.Origin == JournalOriginCoreCommand && (terminal == "succeeded" || terminal == "failed")
	journalTerminal, journalPhase := terminal, "terminal"
	if j.Operation == "controller.acquire" && terminal == "succeeded" && b.PauseState == "resuming" {
		journalTerminal, journalPhase, reportPending = "", "resume_attached", false
	}
	_, e = tx.ExecContext(ctx, `UPDATE journals SET terminal=?,phase=?,result=?,failure_code=?,failure_summary=?,resulting_revision=?,report_pending=?,updated_at=? WHERE command_id=?`, journalTerminal, journalPhase, nullableBytes(patch.Result), patch.FailureCode, patch.FailureSummary, b.Revision, reportPending, now, commandID)
	if e != nil {
		return Binding{}, e
	}
	if e = tx.Commit(); e != nil {
		return Binding{}, e
	}
	b.ActiveCommandID = ""
	return b, nil
}

func applyPatch(b *Binding, p Patch) {
	if p.ClearNativeLocator {
		b.NativeLocator = ""
	}
	if p.BindingState != nil {
		b.BindingState = *p.BindingState
	}
	if p.ConversationState != nil {
		b.ConversationState = *p.ConversationState
	}
	if p.ControllerState != nil {
		b.ControllerState = *p.ControllerState
	}
	if p.TurnState != nil {
		b.TurnState = *p.TurnState
	}
	if p.AttachmentState != nil {
		b.AttachmentState = *p.AttachmentState
	}
	if p.AvailabilityCode != nil {
		b.AvailabilityCode = *p.AvailabilityCode
	}
	if p.MemberID != nil {
		b.MemberID = *p.MemberID
	}
	if p.RequestedSettings != nil {
		b.RequestedSettings = *p.RequestedSettings
	}
	if p.EffectiveSettings != nil {
		b.EffectiveSettings = *p.EffectiveSettings
	}
	if p.ClearEffectiveSettings {
		b.EffectiveSettings = Settings{}
	}
	if p.AvailabilityRetryAt != nil {
		b.AvailabilityRetryAt = parseOptionalTime(*p.AvailabilityRetryAt)
	}
	if p.AvailabilitySummary != nil {
		b.AvailabilitySummary = *p.AvailabilitySummary
	}
}

func (s *Store) ReconcileAbandoned(ctx context.Context, commandID string, evidence Evidence, patch Patch) (Binding, error) {
	if evidence != EvidenceNoEffect && evidence != EvidenceSuccess && evidence != EvidenceUnknown {
		return Binding{}, errors.New("explicit reconciliation evidence required")
	}
	terminal := "failed"
	if evidence == EvidenceSuccess {
		terminal = "succeeded"
	}
	if evidence == EvidenceUnknown {
		terminal = "outcome_unknown"
	}
	return s.Complete(ctx, commandID, terminal, patch)
}

// BeginRestartReconciliation invalidates process-local observations from a
// previous manager lifetime. It deliberately preserves reservations and
// journals: an in-flight native effect must be reconciled through its journal,
// not made runnable merely because the owning process disappeared.
func (s *Store) BeginRestartReconciliation(ctx context.Context) ([]Binding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, bindingSelect+` WHERE controller_state IN ('starting','ready','stopping') OR turn_state='working' OR attachment_state IN ('pending','online') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var affected []Binding
	for rows.Next() {
		binding, scanErr := scanBinding(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		affected = append(affected, binding)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	for index := range affected {
		binding := &affected[index]
		result, updateErr := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='unknown',turn_state='unknown',attachment_state='unknown',availability_code='unknown',availability_observed_at=?,updated_at=? WHERE id=? AND revision=?`, stamp, stamp, binding.ID, binding.Revision)
		if updateErr != nil {
			return nil, updateErr
		}
		if count, _ := result.RowsAffected(); count != 1 {
			return nil, ErrRevision
		}
		binding.Revision++
		binding.ControllerState = "unknown"
		binding.TurnState = "unknown"
		binding.AttachmentState = "unknown"
		binding.AvailabilityCode = "unknown"
		binding.UpdatedAt, _ = time.Parse(time.RFC3339Nano, stamp)
		binding.AvailabilityObservedAt = &binding.UpdatedAt
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return affected, nil
}

// ReconcileControllerAbsent clears one non-reserved controller only after the
// caller has proved that the exact manager-owned process is absent. Active
// commands must finish first so their native-effect boundary remains explicit.
func (s *Store) ReconcileControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence) (Binding, error) {
	return s.reconcileControllerAbsent(ctx, bindingID, expectedRevision, evidence, "")
}

// ReconcileRecordedControllerAbsent consumes only verified exit evidence from
// the latest physical acquisition, atomically with the controller-state change.
func (s *Store) ReconcileRecordedControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, acquisitionID string) (Binding, error) {
	if acquisitionID == "" {
		return Binding{}, errors.New("captured acquisition identity is required")
	}
	return s.reconcileControllerAbsent(ctx, bindingID, expectedRevision, EvidenceOwnedProcessAbsent, acquisitionID)
}

func (s *Store) reconcileControllerAbsent(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence, acquisitionID string) (Binding, error) {
	if bindingID == "" || expectedRevision < 1 || evidence != EvidenceOwnedProcessAbsent {
		return Binding{}, errors.New("explicit controller absence evidence is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if acquisitionID != "" {
		record, found, recordErr := nativeProcessTx(ctx, tx, bindingID)
		if recordErr != nil {
			return Binding{}, recordErr
		}
		if !found || record.AcquisitionID != acquisitionID || !record.Exited {
			return Binding{}, ErrCommandConflict
		}
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.ControllerState != "unknown" || binding.TurnState != "unknown" || binding.AttachmentState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='none',turn_state='idle',availability_summary=NULL,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND controller_state='unknown' AND turn_state='unknown' AND attachment_state='unknown'`, stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

// ReconcileUnexpectedControllerExit records only the process fact proved by a
// retained controller's Done signal. The exact conversation and member remain
// unchanged; no native operation is started. A revision change means another
// operation already owns the binding and must perform its own reconciliation.
func (s *Store) ReconcileUnexpectedControllerExit(ctx context.Context, bindingID string, expectedRevision int64, evidence ControllerAbsenceEvidence) (Binding, error) {
	if bindingID == "" || expectedRevision < 1 || evidence != EvidenceOwnedProcessAbsent {
		return Binding{}, errors.New("explicit controller absence evidence is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.ControllerState != "ready" && binding.ControllerState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	if binding.TurnState != "idle" && binding.TurnState != "working" && binding.TurnState != "unknown" {
		return Binding{}, ErrUnsafeState
	}
	nowTime := time.Now().UTC()
	stamp := nowTime.Format(time.RFC3339Nano)
	const code = "controller_exited"
	const summary = "the managed controller exited unexpectedly"
	turnState := "idle"
	pauseState := binding.PauseState
	if pauseState == "pausing" || pauseState == "fencing" {
		turnState = "unknown"
	}
	if pauseState == "pausing" {
		pauseState = "error"
	}
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,controller_state='none',turn_state=?,pause_state=?,attachment_state='unknown',availability_code='unknown',availability_observed_at=?,last_failure_at=?,last_failure_code=?,last_failure_summary=?,updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND controller_state IN ('ready','unknown') AND turn_state IN ('idle','working','unknown')`, turnState, pauseState, stamp, stamp, code, summary, stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

// ReconcileLiveObservation records one authoritative read from a retained
// managed controller. It changes only volatile native state: requested
// settings, profile identity, member identity, and conversation identity are
// deliberately immutable here. Callers must fence the durable revision and
// their process-local controller generation independently.
//
// Optional native settings remain null when unreadable. Task-state evidence
// is independent of model/effort metadata; a known native task can retain an
// observation timestamp without manufacturing a complete settings pair.
func (s *Store) ReconcileLiveObservation(ctx context.Context, bindingID string, expectedRevision int64, turnState string, effective *Settings) (Binding, error) {
	if bindingID == "" || len(bindingID) > 128 || expectedRevision < 1 {
		return Binding{}, errors.New("valid binding and revision are required")
	}
	if turnState != "idle" && turnState != "working" && turnState != "unknown" {
		return Binding{}, errors.New("invalid live turn observation")
	}
	if turnState == "unknown" {
		if effective != nil {
			return Binding{}, errors.New("unknown live observation cannot retain effective settings")
		}
	} else if effective == nil || validateEffectiveObservation(*effective) != nil {
		return Binding{}, errors.New("a valid effective settings observation is required")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Binding{}, err
	}
	defer tx.Rollback()
	binding, err := getBindingTx(ctx, tx, bindingID)
	if err != nil {
		return Binding{}, err
	}
	if binding.Revision != expectedRevision {
		return Binding{}, ErrRevision
	}
	if binding.ActiveCommandID != "" {
		return Binding{}, ErrReserved
	}
	if binding.NativeLocator == "" || binding.MemberID == "" || binding.BindingState != "managed" ||
		binding.ConversationState != "available" || binding.ControllerState != "ready" || binding.AttachmentState != "online" {
		return Binding{}, ErrUnsafeState
	}

	availability := "unknown"
	if turnState == "idle" {
		availability = "ready"
	} else if turnState == "working" {
		availability = "busy"
	}
	unchanged := binding.TurnState == turnState && binding.AvailabilityCode == availability
	if effective == nil {
		unchanged = unchanged && settingsEqual(binding.EffectiveSettings, Settings{})
	} else {
		unchanged = unchanged && binding.EffectiveSettings.ObservedAt != nil && settingsAxesEqual(binding.EffectiveSettings, *effective)
	}
	if unchanged {
		return binding, nil
	}

	settings := Settings{}
	if effective != nil {
		settings = *effective
	}
	nowTime := time.Now().UTC()
	stamp := nowTime.Format(time.RFC3339Nano)
	result, err := tx.ExecContext(ctx, `UPDATE bindings SET revision=revision+1,turn_state=?,availability_code=?,availability_observed_at=?,effective_model=NULLIF(?,''),effective_reasoning_effort=NULLIF(?,''),effective_sandbox=NULLIF(?,''),effective_account_context=NULLIF(?,''),effective_settings_observed_at=NULLIF(?,''),updated_at=? WHERE id=? AND revision=? AND active_command_id IS NULL AND binding_state='managed' AND conversation_state='available' AND controller_state='ready' AND attachment_state='online'`,
		turnState, availability, stamp, nullableSetting(settings.Model), nullableSetting(settings.ReasoningEffort), nullableSetting(settings.Sandbox), nullableSetting(settings.AccountContext), nullableSetting(settings.ObservedAt), stamp, binding.ID, binding.Revision)
	if err != nil {
		return Binding{}, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return Binding{}, ErrRevision
	}
	if err = tx.Commit(); err != nil {
		return Binding{}, err
	}
	return s.Get(ctx, binding.ID)
}

func (s *Store) Get(ctx context.Context, id string) (Binding, error) {
	return scanBinding(s.db.QueryRowContext(ctx, bindingSelect+` WHERE id=?`, id))
}
func (s *Store) GetByOrigin(ctx context.Context, commandID string) (Binding, error) {
	return scanBinding(s.db.QueryRowContext(ctx, bindingSelect+` WHERE origin_command_id=?`, commandID))
}
func (s *Store) Journal(ctx context.Context, id string) (Journal, bool, error) {
	row := s.db.QueryRowContext(ctx, journalSelect+` WHERE command_id=?`, id)
	j, e := scanJournal(row)
	if errors.Is(e, sql.ErrNoRows) {
		return Journal{}, false, nil
	}
	return j, e == nil, e
}

func (s *Store) ListIncompleteJournals(ctx context.Context, limit int) ([]Journal, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("incomplete journal limit outside 1..1000")
	}
	rows, err := s.db.QueryContext(ctx, journalSelect+` WHERE terminal='' ORDER BY created_at,command_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Journal, 0)
	for rows.Next() {
		journal, scanErr := scanJournal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, journal)
	}
	return result, rows.Err()
}

// ListPendingReports returns only locally proven terminal command outcomes
// whose acknowledgement by Teamup has not yet been recorded. Uncertain local
// outcomes are deliberately ineligible for late proof.
func (s *Store) ListPendingReports(ctx context.Context, limit int) ([]Journal, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("pending report limit outside 1..1000")
	}
	rows, err := s.db.QueryContext(ctx, journalSelect+` WHERE origin='core_command' AND report_pending=1 AND terminal IN ('succeeded','failed') ORDER BY created_at,command_id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Journal, 0)
	for rows.Next() {
		journal, scanErr := scanJournal(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, journal)
	}
	return result, rows.Err()
}

// MarkReportSettled durably records that Teamup accepted the exact result.
// Commands without an eligible journal (including queries and uncertain
// outcomes) are intentional no-ops.
func (s *Store) MarkReportSettled(ctx context.Context, commandID string) error {
	if !commandIDPattern.MatchString(commandID) {
		return errors.New("invalid command ID")
	}
	_, err := s.db.ExecContext(ctx, `UPDATE journals SET report_pending=0 WHERE command_id=? AND report_pending=1 AND terminal IN ('succeeded','failed')`, commandID)
	return err
}

func (s *Store) List(ctx context.Context, after string, limit int) ([]Binding, string, error) {
	if limit <= 0 || limit > 100 {
		return nil, "", errors.New("limit outside 1..100")
	}
	rows, e := s.db.QueryContext(ctx, bindingSelect+` WHERE id>? ORDER BY id LIMIT ?`, after, limit+1)
	if e != nil {
		return nil, "", e
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, e := scanBinding(rows)
		if e != nil {
			return nil, "", e
		}
		out = append(out, b)
	}
	next := ""
	if len(out) > limit {
		next = out[limit-1].ID
		out = out[:limit]
	}
	return out, next, rows.Err()
}

const bindingSelect = `SELECT id,origin_command_id,profile_id,adapter_id,adapter_version,subject_namespace,COALESCE(native_locator,''),COALESCE(member_id,''),profile_snapshot,revision,binding_state,conversation_state,controller_state,turn_state,attachment_state,availability_code,COALESCE(requested_model,''),COALESCE(requested_reasoning_effort,''),COALESCE(requested_sandbox,''),COALESCE(requested_account_context,''),COALESCE(effective_model,''),COALESCE(effective_reasoning_effort,''),COALESCE(effective_sandbox,''),COALESCE(effective_account_context,''),COALESCE(effective_settings_observed_at,''),COALESCE(availability_retry_at,''),COALESCE(availability_summary,''),COALESCE(active_command_id,''),created_at,updated_at,COALESCE(availability_observed_at,''),COALESCE(last_acquired_at,''),COALESCE(last_released_at,''),COALESCE(last_online_at,''),COALESCE(last_failure_at,''),COALESCE(last_failure_code,''),COALESCE(last_failure_summary,''),pause_state,COALESCE(pause_command_id,''),COALESCE(pause_token,''),pause_fence_expected_revision,pause_fence_revision,COALESCE(control_owner,''),COALESCE(pending_control_claim,''),COALESCE(pending_owner_release,''),desired_running,COALESCE(desired_source_acquisition_id,''),recovery_attempt_consumed,COALESCE(service_id,''),enablement_revision,intentional_stop_count FROM bindings`
const journalSelect = `SELECT command_id,input_digest,operation,binding_id,target_revision,phase,COALESCE(correlation_key,''),terminal,COALESCE(result,''),failure_code,failure_summary,resulting_revision,report_pending,origin,COALESCE(source_acquisition_id,''),COALESCE(service_id,''),enablement_revision,intentional_stop_count,has_service_context,created_at,updated_at FROM journals`

type scanner interface{ Scan(...any) error }

func scanBinding(r scanner) (Binding, error) {
	var b Binding
	var c, u, availability, retryAt, availabilitySummary, acquired, released, online, failureAt, failureCode, failureSummary string
	var requestedModel, requestedEffort, requestedSandbox, requestedAccount string
	var effectiveModel, effectiveEffort, effectiveSandbox, effectiveAccount, effectiveObservedAt string
	var ownerRaw, claimRaw, releaseRaw []byte
	e := r.Scan(&b.ID, &b.OriginCommandID, &b.ProfileID, &b.AdapterID, &b.AdapterVersion, &b.SubjectNamespace, &b.NativeLocator, &b.MemberID, &b.ProfileSnapshot, &b.Revision, &b.BindingState, &b.ConversationState, &b.ControllerState, &b.TurnState, &b.AttachmentState, &b.AvailabilityCode, &requestedModel, &requestedEffort, &requestedSandbox, &requestedAccount, &effectiveModel, &effectiveEffort, &effectiveSandbox, &effectiveAccount, &effectiveObservedAt, &retryAt, &availabilitySummary, &b.ActiveCommandID, &c, &u, &availability, &acquired, &released, &online, &failureAt, &failureCode, &failureSummary, &b.PauseState, &b.PauseCommandID, &b.PauseToken, &b.PauseFenceExpectedRevision, &b.PauseFenceRevision, &ownerRaw, &claimRaw, &releaseRaw, &b.DesiredRunning, &b.DesiredSourceAcquisitionID, &b.RecoveryAttemptConsumed, &b.ServiceID, &b.EnablementRevision, &b.IntentionalStopCount)
	if errors.Is(e, sql.ErrNoRows) {
		return b, ErrNotFound
	}
	if e == nil {
		if len(ownerRaw) != 0 {
			if err := json.Unmarshal(ownerRaw, &b.ControlOwner); err != nil {
				return b, err
			}
		}
		if len(claimRaw) != 0 {
			if err := json.Unmarshal(claimRaw, &b.PendingControlClaim); err != nil {
				return b, err
			}
		}
		if len(releaseRaw) != 0 {
			if err := json.Unmarshal(releaseRaw, &b.PendingOwnerRelease); err != nil {
				return b, err
			}
		}
		b.CreatedAt, _ = time.Parse(time.RFC3339Nano, c)
		b.UpdatedAt, _ = time.Parse(time.RFC3339Nano, u)
		b.AvailabilityObservedAt = parseOptionalTime(availability)
		b.AvailabilityRetryAt = parseOptionalTime(retryAt)
		b.AvailabilitySummary = availabilitySummary
		b.RequestedSettings = Settings{Model: stringPointer(requestedModel), ReasoningEffort: stringPointer(requestedEffort), Sandbox: stringPointer(requestedSandbox), AccountContext: stringPointer(requestedAccount)}
		b.EffectiveSettings = Settings{Model: stringPointer(effectiveModel), ReasoningEffort: stringPointer(effectiveEffort), Sandbox: stringPointer(effectiveSandbox), AccountContext: stringPointer(effectiveAccount), ObservedAt: stringPointer(effectiveObservedAt)}
		b.LastAcquiredAt = parseOptionalTime(acquired)
		b.LastReleasedAt = parseOptionalTime(released)
		b.LastOnlineAt = parseOptionalTime(online)
		b.LastFailureAt = parseOptionalTime(failureAt)
		if failureCode != "" {
			b.LastFailure = &Failure{Code: failureCode, Summary: failureSummary, ObservedAt: failureAt}
		}
	}
	return b, e
}
func scanJournal(r scanner) (Journal, error) {
	var j Journal
	var c, u string
	var result []byte
	e := r.Scan(&j.CommandID, &j.InputDigest, &j.Operation, &j.BindingID, &j.TargetRevision, &j.Phase, &j.CorrelationKey, &j.Terminal, &result, &j.FailureCode, &j.FailureSummary, &j.ResultingRevision, &j.ReportPending, &j.Origin, &j.SourceAcquisitionID, &j.ServiceID, &j.EnablementRevision, &j.IntentionalStopCount, &j.HasServiceContext, &c, &u)
	if e == nil {
		j.Result = append(json.RawMessage(nil), result...)
		j.CreatedAt, _ = time.Parse(time.RFC3339Nano, c)
		j.UpdatedAt, _ = time.Parse(time.RFC3339Nano, u)
	}
	return j, e
}
func getBindingTx(ctx context.Context, tx *sql.Tx, id string) (Binding, error) {
	return scanBinding(tx.QueryRowContext(ctx, bindingSelect+` WHERE id=?`, id))
}
func getJournalTx(ctx context.Context, tx *sql.Tx, id string) (Journal, bool, error) {
	j, e := scanJournal(tx.QueryRowContext(ctx, journalSelect+` WHERE command_id=?`, id))
	if errors.Is(e, sql.ErrNoRows) {
		return Journal{}, false, nil
	}
	return j, e == nil, e
}
func validateCommand(id, digest string) error {
	if !commandIDPattern.MatchString(id) || !digestPattern.MatchString(digest) {
		return errors.New("invalid command or digest")
	}
	return nil
}
func validateSpawn(r SpawnRequest) error {
	if !profileIDPattern.MatchString(r.ProfileID) || !tokenPattern.MatchString(r.AdapterID) || !validText(r.AdapterVersion, 128) || !namespacePattern.MatchString(r.SubjectNamespace) || len(r.ProfileSnapshot) == 0 || len(r.ProfileSnapshot) > maximumProfileSnapshot || !json.Valid(r.ProfileSnapshot) {
		return errors.New("invalid spawn request")
	}
	if _, err := requestedFromProfile(r.ProfileSnapshot); err != nil {
		return err
	}
	return nil
}

func validateEnroll(r EnrollRequest) error {
	base := SpawnRequest{
		CommandID: r.CommandID, InputDigest: r.InputDigest, ProfileID: r.ProfileID,
		AdapterID: r.AdapterID, AdapterVersion: r.AdapterVersion,
		SubjectNamespace: r.SubjectNamespace,
		ProfileSnapshot:  r.ProfileSnapshot,
	}
	if err := validateSpawn(base); err != nil {
		return errors.New("invalid enroll request")
	}
	if !validText(r.NativeLocator, 4096) || validateRequestedSettings(r.RequestedSettings) != nil {
		return errors.New("invalid enroll request")
	}
	profileSettings, err := requestedFromProfile(r.ProfileSnapshot)
	if err != nil || !settingsEqual(profileSettings, r.RequestedSettings) {
		return errors.New("enrollment profile does not contain the adopted requested settings")
	}
	return nil
}

func enrollMatchesBinding(request EnrollRequest, binding Binding) bool {
	return binding.NativeLocator == request.NativeLocator && enrollMatchesBindingWithoutLocator(request, binding)
}

func enrollMatchesBindingWithoutLocator(request EnrollRequest, binding Binding) bool {
	return binding.OriginCommandID == request.CommandID &&
		binding.ProfileID == request.ProfileID && binding.AdapterID == request.AdapterID &&
		binding.AdapterVersion == request.AdapterVersion && binding.SubjectNamespace == request.SubjectNamespace &&
		settingsEqual(binding.RequestedSettings, request.RequestedSettings)
}

func requestedFromProfile(raw json.RawMessage) (Settings, error) {
	var profile struct {
		Adapter         string `json:"adapter"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
		Sandbox         string `json:"sandbox"`
		AccountContext  string `json:"account_context"`
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return Settings{}, errors.New("profile snapshot must be a JSON object")
	}
	if _, retained := object["workspace"]; retained {
		return Settings{}, errors.New("profile snapshot must not retain a workspace path")
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		return Settings{}, errors.New("profile snapshot contains invalid requested settings")
	}
	if (profile.Model != "" && !validText(profile.Model, 128)) ||
		(profile.ReasoningEffort != "" && !validText(profile.ReasoningEffort, 64)) || !validText(profile.Sandbox, 128) {
		return Settings{}, errors.New("profile snapshot contains invalid requested settings")
	}
	if profile.AccountContext != "" && !accountPattern.MatchString(profile.AccountContext) {
		return Settings{}, errors.New("profile snapshot contains an invalid account context fingerprint")
	}
	return Settings{
		Model: stringPointer(profile.Model), ReasoningEffort: stringPointer(profile.ReasoningEffort),
		Sandbox: stringPointer(profile.Sandbox), AccountContext: stringPointer(profile.AccountContext),
	}, nil
}

func validateRequestedSettings(settings Settings) error {
	if (settings.Model != nil && !validText(*settings.Model, 128)) ||
		(settings.ReasoningEffort != nil && !validText(*settings.ReasoningEffort, 64)) ||
		settings.Sandbox == nil || !validText(*settings.Sandbox, 128) ||
		(settings.AccountContext != nil && !accountPattern.MatchString(*settings.AccountContext)) ||
		settings.ObservedAt != nil {
		return errors.New("invalid requested settings")
	}
	return nil
}

func validateEffectiveObservation(settings Settings) error {
	if settings.ObservedAt == nil || !validRFC3339(*settings.ObservedAt) ||
		!validOptionalSetting(settings.Model, 256) || !validOptionalSetting(settings.ReasoningEffort, 128) || !validOptionalSetting(settings.Sandbox, 128) ||
		(settings.AccountContext != nil && !accountPattern.MatchString(*settings.AccountContext)) {
		return errors.New("invalid effective settings observation")
	}
	return nil
}

func validatePatch(p Patch) error {
	allowed := func(value *string, values ...string) bool {
		if value == nil {
			return true
		}
		for _, candidate := range values {
			if *value == candidate {
				return true
			}
		}
		return false
	}
	if !allowed(p.BindingState, "creating", "managed", "failed") || !allowed(p.ConversationState, "available", "unavailable", "unknown") || !allowed(p.ControllerState, "none", "starting", "ready", "stopping", "unknown") || !allowed(p.TurnState, "idle", "working", "unknown") || !allowed(p.AttachmentState, "offline", "pending", "online", "unknown") || !allowed(p.AvailabilityCode, "ready", "busy", "setup_required", "auth_required", "quota_exhausted", "provider_unavailable", "context_mismatch", "unverified", "unknown") {
		return errors.New("patch contains an invalid state")
	}
	if p.MemberID != nil && !validText(*p.MemberID, 132) {
		return errors.New("invalid member ID")
	}
	if p.RequestedSettings != nil {
		if err := validateRequestedSettings(*p.RequestedSettings); err != nil {
			return err
		}
	}
	if p.EffectiveSettings != nil {
		if p.EffectiveSettings.ObservedAt == nil || !validRFC3339(*p.EffectiveSettings.ObservedAt) ||
			!validOptionalSetting(p.EffectiveSettings.Model, 256) ||
			!validOptionalSetting(p.EffectiveSettings.ReasoningEffort, 128) ||
			!validOptionalSetting(p.EffectiveSettings.Sandbox, 128) ||
			(p.EffectiveSettings.AccountContext != nil && !accountPattern.MatchString(*p.EffectiveSettings.AccountContext)) {
			return errors.New("invalid effective settings observation")
		}
	}
	if p.ClearEffectiveSettings && p.EffectiveSettings != nil {
		return errors.New("effective settings cannot be set and cleared together")
	}
	if p.AvailabilityRetryAt != nil && *p.AvailabilityRetryAt != "" && !validRFC3339(*p.AvailabilityRetryAt) {
		return errors.New("invalid availability retry time")
	}
	if p.AvailabilitySummary != nil && *p.AvailabilitySummary != "" && !validText(*p.AvailabilitySummary, 1024) {
		return errors.New("invalid availability summary")
	}
	if (p.FailureCode != "" && !validText(p.FailureCode, 64)) || (p.FailureSummary != "" && !validText(p.FailureSummary, 1024)) {
		return errors.New("invalid failure text")
	}
	if len(p.Result) > 1<<20 || (len(p.Result) > 0 && !json.Valid(p.Result)) {
		return errors.New("invalid result")
	}
	return nil
}
func validText(value string, limit int) bool {
	return value != "" && len(value) <= limit && value == strings.TrimSpace(value) && !strings.ContainsRune(value, 0)
}
func validOptionalSetting(value *string, limit int) bool {
	return value == nil || validText(*value, limit)
}
func validRFC3339(value string) bool {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	_, offset := parsed.Zone()
	return err == nil && offset == 0 && parsed.Format(time.RFC3339Nano) == value
}
func validateSuccess(operation string, b Binding, recoveredControllerAbsent bool) error {
	switch operation {
	case "worker.spawn", "worker.enroll", "controller.acquire":
		validController := b.ControllerState == "ready" && b.AttachmentState == "online" && !recoveredControllerAbsent
		if recoveredControllerAbsent {
			validController = (operation == "worker.spawn" || operation == "worker.enroll") && b.ControllerState == "none" && b.AttachmentState == "unknown"
		}
		settingsValid := true
		if operation == "worker.enroll" {
			settingsValid = validateRequestedSettings(b.RequestedSettings) == nil && validateEffectiveObservation(b.EffectiveSettings) == nil
		}
		if b.NativeLocator == "" || b.MemberID == "" || b.BindingState != "managed" || b.ConversationState != "available" || !validController || b.TurnState != "idle" || !settingsValid {
			return ErrUnsafeState
		}
	case "controller.release":
		if b.NativeLocator == "" || b.MemberID == "" || b.ControllerState != "none" || b.TurnState != "idle" || b.AttachmentState != "unknown" {
			return ErrUnsafeState
		}
	case "worker.configure":
		if b.NativeLocator == "" || b.MemberID == "" || b.BindingState != "managed" || b.ConversationState != "available" || b.ControllerState != "ready" || (b.TurnState != "idle" && b.TurnState != "working") || validateRequestedSettings(b.RequestedSettings) != nil || b.EffectiveSettings.Model == nil || b.EffectiveSettings.ObservedAt == nil {
			return ErrUnsafeState
		}
	default:
		return ErrUnsafeState
	}
	return nil
}
func validateSuccessPatch(operation string, p Patch) error {
	matches := func(value *string, wanted string) bool { return value == nil || *value == wanted }
	switch operation {
	case "worker.spawn", "controller.acquire":
		if !matches(p.BindingState, "managed") || !matches(p.ConversationState, "available") || !matches(p.ControllerState, "ready") || !matches(p.TurnState, "idle") || !matches(p.AttachmentState, "online") || !matches(p.AvailabilityCode, "ready") {
			return ErrUnsafeState
		}
	case "worker.enroll":
		if !matches(p.BindingState, "managed") || !matches(p.ConversationState, "available") || !matches(p.ControllerState, "ready") || !matches(p.TurnState, "idle") || !matches(p.AttachmentState, "online") || !matches(p.AvailabilityCode, "ready") || p.RequestedSettings != nil || p.EffectiveSettings == nil || p.ClearNativeLocator || p.ClearEffectiveSettings || p.ConfigureControllerAbsent {
			return ErrUnsafeState
		}
	case "controller.release":
		if !matches(p.ControllerState, "none") || !matches(p.TurnState, "idle") || !matches(p.AttachmentState, "unknown") {
			return ErrUnsafeState
		}
	case "worker.configure":
		if p.BindingState != nil || p.ConversationState != nil || p.ControllerState != nil || p.TurnState != nil || p.AttachmentState != nil || p.AvailabilityCode != nil || p.AvailabilityRetryAt != nil || p.AvailabilitySummary != nil || p.RequestedSettings == nil || p.EffectiveSettings == nil || p.ClearEffectiveSettings || p.ConfigureControllerAbsent {
			return ErrUnsafeState
		}
	default:
		return ErrUnsafeState
	}
	return nil
}
func jsonEquivalent(left, right json.RawMessage) bool {
	if len(left) == 0 || string(left) == "null" {
		return len(right) == 0 || string(right) == "null"
	}
	if len(right) == 0 || string(right) == "null" {
		return false
	}
	var a, b any
	if json.Unmarshal(left, &a) != nil || json.Unmarshal(right, &b) != nil {
		return false
	}
	encodedA, _ := json.Marshal(a)
	encodedB, _ := json.Marshal(b)
	return bytes.Equal(encodedA, encodedB)
}
func patchMatchesBinding(p Patch, b Binding) bool {
	matches := func(value *string, current string) bool { return value == nil || *value == current }
	if !matches(p.BindingState, b.BindingState) || !matches(p.ConversationState, b.ConversationState) ||
		!matches(p.ControllerState, b.ControllerState) || !matches(p.TurnState, b.TurnState) ||
		!matches(p.AttachmentState, b.AttachmentState) || !matches(p.AvailabilityCode, b.AvailabilityCode) ||
		!matches(p.MemberID, b.MemberID) || !matches(p.AvailabilitySummary, b.AvailabilitySummary) {
		return false
	}
	if p.AvailabilityRetryAt != nil && nullableTime(b.AvailabilityRetryAt) != *p.AvailabilityRetryAt {
		return false
	}
	if p.EffectiveSettings != nil && !settingsEqual(*p.EffectiveSettings, b.EffectiveSettings) {
		return false
	}
	if p.RequestedSettings != nil && !settingsEqual(*p.RequestedSettings, b.RequestedSettings) {
		return false
	}
	if p.ClearEffectiveSettings && !settingsEqual(Settings{}, b.EffectiveSettings) {
		return false
	}
	if p.ClearNativeLocator && b.NativeLocator != "" {
		return false
	}
	if p.ConfigureControllerAbsent && (b.ControllerState != "none" || b.TurnState != "idle" || b.AttachmentState != "unknown") {
		return false
	}
	return true
}
func settingsEqual(left, right Settings) bool {
	return pointerEqual(left.Model, right.Model) && pointerEqual(left.ReasoningEffort, right.ReasoningEffort) &&
		pointerEqual(left.Sandbox, right.Sandbox) && pointerEqual(left.AccountContext, right.AccountContext) &&
		pointerEqual(left.ObservedAt, right.ObservedAt)
}
func settingsAxesEqual(left, right Settings) bool {
	return pointerEqual(left.Model, right.Model) && pointerEqual(left.ReasoningEffort, right.ReasoningEffort) &&
		pointerEqual(left.Sandbox, right.Sandbox) && pointerEqual(left.AccountContext, right.AccountContext)
}
func effectiveMatchesRequested(requested, effective Settings) bool {
	return effective.ObservedAt != nil && pointerEqual(requested.Model, effective.Model) &&
		pointerEqual(requested.ReasoningEffort, effective.ReasoningEffort) &&
		pointerEqual(requested.Sandbox, effective.Sandbox) &&
		pointerEqual(requested.AccountContext, effective.AccountContext)
}
func pointerEqual(left, right *string) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}
func newBindingID() (string, error) {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return "", e
	}
	return "bnd_" + hex.EncodeToString(b[:]), nil
}
func isUnique(err error) bool {
	return err != nil && regexp.MustCompile(`(?i)unique constraint`).MatchString(err.Error())
}
func nullableBytes(v []byte) any {
	if len(v) == 0 {
		return nil
	}
	return v
}
func parseOptionalTime(v string) *time.Time {
	if v == "" {
		return nil
	}
	parsed, e := time.Parse(time.RFC3339Nano, v)
	if e != nil {
		return nil
	}
	return &parsed
}
func nullableTime(v *time.Time) string {
	if v == nil {
		return ""
	}
	return v.Format(time.RFC3339Nano)
}
func nullableSetting(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func nullableString(v *Failure) string {
	if v == nil {
		return ""
	}
	return v.Code
}
func nullableFailureSummary(v *Failure) string {
	if v == nil {
		return ""
	}
	return v.Summary
}
