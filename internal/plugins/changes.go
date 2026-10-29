package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

// ServiceChangeRateLimited refuses a batch the bucket cannot yet cover. It
// names the two settings that shape the bucket.
type ServiceChangeRateLimited struct {
	RetryAfter int
	RatePerS   int64
	Burst      int64
}

func (e *ServiceChangeRateLimited) Error() string {
	return fmt.Sprintf("service change rate exceeded (service_change_rate_per_s=%d, service_change_burst=%d)", e.RatePerS, e.Burst)
}

// ServiceChangeTooLarge refuses a batch with more changes than the bucket can
// ever hold, so waiting would never admit it.
type ServiceChangeTooLarge struct {
	Count int
	Burst int64
}

func (e *ServiceChangeTooLarge) Error() string {
	return fmt.Sprintf("service change batch of %d exceeds service_change_burst (%d)", e.Count, e.Burst)
}

type serviceChangeBucket struct {
	tokens  float64
	updated time.Time
}

var (
	ErrServiceChangeInvalid   = errors.New("invalid service change publication")
	ErrServiceChangeFence     = errors.New("service change session is fenced")
	ErrServiceNotReady        = errors.New("service is not ready")
	ErrResourceTypeUndeclared = errors.New("resource type is not declared")
	ErrResourceQuotaExceeded  = errors.New("resource quota exceeded")
	ErrPublishedReadMissing   = errors.New("published resource read operation is missing")
)

type ServiceChange struct {
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
	Revision     int64  `json:"revision"`
	Tombstone    bool   `json:"tombstone,omitempty"`
}
type ServiceChangesRequest struct {
	Changes []ServiceChange `json:"changes"`
}
type ServiceChangeResult struct {
	Status string `json:"status"`
}
type ServiceChangesResult struct {
	AcceptedThroughSequence int64                 `json:"accepted_through_sequence"`
	Results                 []ServiceChangeResult `json:"results"`
}

func (host *Host) PublishServiceChanges(ctx context.Context, credential session.Credential, serviceID string, request ServiceChangesRequest) (ServiceChangesResult, error) {
	auth, err := host.repository.AuthenticateService(ctx, credential)
	if err != nil {
		return ServiceChangesResult{}, err
	}
	if auth.ServiceID != serviceID {
		return ServiceChangesResult{}, ErrServiceChangeFence
	}
	host.mu.Lock()
	process := host.processes[auth.PluginID]
	if process == nil || process.sessionID != auth.Session.ID || process.publication == nil || !process.publication.Ready {
		host.mu.Unlock()
		return ServiceChangesResult{}, ErrServiceNotReady
	}
	declared := append([]PublishedResource(nil), process.publishedResources...)
	limits := host.repository.Settings()
	host.mu.Unlock()
	return host.repository.publishServiceChangesAdmitted(ctx, auth, declared, request, func() (func(bool), error) {
		// A batch larger than the burst can never be admitted by waiting, so it
		// is refused before the bucket is touched.
		if int64(len(request.Changes)) > limits.ServiceChangeBurst {
			return nil, &ServiceChangeTooLarge{Count: len(request.Changes), Burst: limits.ServiceChangeBurst}
		}
		now := host.now().UTC()
		bucket := host.changeBuckets[serviceID]
		if bucket.updated.IsZero() {
			bucket.tokens = float64(limits.ServiceChangeBurst)
			bucket.updated = now
		}
		bucket.tokens += now.Sub(bucket.updated).Seconds() * float64(limits.ServiceChangeRatePerS)
		if bucket.tokens > float64(limits.ServiceChangeBurst) {
			bucket.tokens = float64(limits.ServiceChangeBurst)
		}
		bucket.updated = now
		if bucket.tokens < float64(len(request.Changes)) {
			missing := float64(len(request.Changes)) - bucket.tokens
			retry := int(missing / float64(limits.ServiceChangeRatePerS))
			if float64(retry)*float64(limits.ServiceChangeRatePerS) < missing {
				retry++
			}
			host.changeBuckets[serviceID] = bucket
			return nil, &ServiceChangeRateLimited{RetryAfter: retry, RatePerS: limits.ServiceChangeRatePerS, Burst: limits.ServiceChangeBurst}
		}
		bucket.tokens -= float64(len(request.Changes))
		host.changeBuckets[serviceID] = bucket
		if host.afterServiceChangeAdmission != nil {
			host.afterServiceChangeAdmission()
		}
		return func(committed bool) {
			if committed {
				return
			}
			bucket := host.changeBuckets[serviceID]
			bucket.tokens += float64(len(request.Changes))
			if bucket.tokens > float64(limits.ServiceChangeBurst) {
				bucket.tokens = float64(limits.ServiceChangeBurst)
			}
			host.changeBuckets[serviceID] = bucket
		}, nil
	})
}

func (repository *ProjectRepository) publishServiceChanges(ctx context.Context, auth ServiceSession, declarations []PublishedResource, request ServiceChangesRequest) (ServiceChangesResult, error) {
	return repository.publishServiceChangesAdmitted(ctx, auth, declarations, request, nil)
}

func (repository *ProjectRepository) publishServiceChangesAdmitted(ctx context.Context, auth ServiceSession, declarations []PublishedResource, request ServiceChangesRequest, admit func() (func(bool), error)) (ServiceChangesResult, error) {
	if len(request.Changes) < 1 {
		return ServiceChangesResult{}, ErrServiceChangeInvalid
	}
	byType := map[string]PublishedResource{}
	for _, d := range declarations {
		byType[d.Type] = d
	}
	seen := map[string]bool{}
	for _, change := range request.Changes {
		if !utf8.ValidString(change.ResourceID) || len(change.ResourceID) < 1 || len(change.ResourceID) > 128 || change.Revision < 1 || change.Revision > 9007199254740991 {
			return ServiceChangesResult{}, ErrServiceChangeInvalid
		}
		d, ok := byType[change.ResourceType]
		if !ok {
			return ServiceChangesResult{}, ErrResourceTypeUndeclared
		}
		if !regexp.MustCompile(d.IDPattern).MatchString(change.ResourceID) {
			return ServiceChangesResult{}, ErrServiceChangeInvalid
		}
		key := change.ResourceType + "\x00" + change.ResourceID
		if seen[key] {
			return ServiceChangesResult{}, ErrServiceChangeInvalid
		}
		seen[key] = true
	}
	repository.mu.Lock()
	defer repository.mu.Unlock()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return ServiceChangesResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, auth, repository.now().UTC()); err != nil {
		return ServiceChangesResult{}, err
	}
	launch, exists := repository.serviceLaunches[auth.Session.ID]
	if !exists || !launch.readyPublished {
		return ServiceChangesResult{}, ErrServiceNotReady
	}
	// Validate quota against the post-batch register before applying anything.
	for typ, declaration := range byType {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM service_resources WHERE service_id=? AND resource_type=? AND retired=0`, auth.ServiceID, typ).Scan(&active); err != nil {
			return ServiceChangesResult{}, err
		}
		for _, c := range request.Changes {
			if c.ResourceType == typ {
				var exists int
				_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM service_resources WHERE service_id=? AND resource_type=? AND resource_id=? AND retired=0`, auth.ServiceID, typ, c.ResourceID).Scan(&exists)
				if exists == 0 {
					active++
				}
			}
		}
		if active > declaration.MaxActive {
			return ServiceChangesResult{}, ErrResourceQuotaExceeded
		}
	}
	// Reserve only after every refusal condition has been checked while the
	// repository lock and write transaction keep the validated fence, ready
	// state and quota stable through application. The settlement refunds every
	// post-admission failure and keeps the debit only after commit.
	committed := false
	if admit != nil {
		settle, err := admit()
		if err != nil {
			return ServiceChangesResult{}, err
		}
		defer func() { settle(committed) }()
	}
	results := make([]ServiceChangeResult, len(request.Changes))
	for i, change := range request.Changes {
		var oldRevision int64
		var retired bool
		err := tx.QueryRowContext(ctx, `SELECT revision,retired FROM service_resources WHERE service_id=? AND resource_type=? AND resource_id=?`, auth.ServiceID, change.ResourceType, change.ResourceID).Scan(&oldRevision, &retired)
		if err == nil && !retired && change.Revision <= oldRevision {
			if change.Revision == oldRevision {
				results[i].Status = "duplicate"
			} else {
				results[i].Status = "stale"
			}
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ServiceChangesResult{}, err
		}
		sequence, err := storage.AllocateProjectSequence(ctx, tx)
		if err != nil {
			return ServiceChangesResult{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO service_resources(service_id,resource_type,resource_id,revision,tombstone,retired,sequence,updated_at_us) VALUES(?,?,?,?,?,0,?,?) ON CONFLICT(service_id,resource_type,resource_id) DO UPDATE SET revision=excluded.revision,tombstone=excluded.tombstone,retired=0,sequence=excluded.sequence,updated_at_us=excluded.updated_at_us`, auth.ServiceID, change.ResourceType, change.ResourceID, change.Revision, change.Tombstone, sequence, repository.now().UTC().UnixMicro())
		if err != nil {
			return ServiceChangesResult{}, err
		}
		results[i].Status = "applied"
	}
	watermark, err := storage.ProjectSequenceWatermark(ctx, tx)
	if err != nil {
		return ServiceChangesResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ServiceChangesResult{}, err
	}
	committed = true
	repository.notifyCommandEventCommitted()
	return ServiceChangesResult{AcceptedThroughSequence: watermark, Results: results}, nil
}

func (repository *ProjectRepository) markServiceReady(ctx context.Context, auth ServiceSession) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if err := verifyCurrentServiceSession(ctx, tx, repository.serverInstanceID, auth, repository.now().UTC()); err != nil {
		return err
	}
	launch, exists := repository.serviceLaunches[auth.Session.ID]
	if !exists {
		return ErrServiceSessionFence
	}
	if launch.readyPublished {
		var previous string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM durable_events WHERE target_service_id=? AND event_type='service.runtime.updated' ORDER BY sequence DESC LIMIT 1`, auth.ServiceID).Scan(&previous)
		if err != nil {
			return err
		}
		if previous == "ready" {
			return nil
		}
		if _, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.runtime.updated", "ready"); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		repository.notifyCommandEventCommitted()
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE service_resources SET tombstone=1,retired=1 WHERE service_id=?`, auth.ServiceID); err != nil {
		return err
	}
	if _, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.resources.reset", ""); err != nil {
		return err
	}
	if _, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.runtime.updated", "ready"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	launch.readyPublished = true
	repository.serviceLaunches[auth.Session.ID] = launch
	repository.notifyCommandEventCommitted()
	return nil
}

// recordRuntimeState is called with the host's lifecycle/launch fence held.
func (repository *ProjectRepository) recordRuntimeState(ctx context.Context, serviceID, state string) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	var previous string
	err = tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM durable_events WHERE target_service_id=? AND event_type='service.runtime.updated' ORDER BY sequence DESC LIMIT 1`, serviceID).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if previous == state {
		return nil
	}
	if _, err := repository.appendLifecycleEvent(ctx, tx, ServiceSession{ServiceID: serviceID}, "service.runtime.updated", state); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	repository.notifyCommandEventCommitted()
	return nil
}

func (repository *ProjectRepository) reapEventModel(ctx context.Context) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	_, err := repository.store.DB().ExecContext(ctx, `DELETE FROM service_resources WHERE rowid IN (SELECT rowid FROM service_resources WHERE retired=1 LIMIT 1000)`)
	return err
}

func (repository *ProjectRepository) appendLifecycleEvent(ctx context.Context, tx *sql.Tx, auth ServiceSession, eventType, state string) (int64, error) {
	seq, err := storage.AllocateProjectSequence(ctx, tx)
	if err != nil {
		return 0, err
	}
	id, err := identity.GenerateFrom("evt", repository.entropy)
	if err != nil {
		return 0, err
	}
	var lifecycle any
	if state != "" {
		lifecycle = state
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,target_service_id,lifecycle_state,payload_json) VALUES(?,?,?,1,?,'system','service',?,?,?,?, '{}')`, seq, id, eventType, repository.now().UTC().UnixMicro(), auth.ServiceID, eventType, auth.ServiceID, lifecycle)
	if err != nil {
		return 0, fmt.Errorf("append lifecycle event: %w", err)
	}
	return seq, nil
}
