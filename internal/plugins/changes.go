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
	return fmt.Sprintf("service change rate exceeded: service_change_rate_per_s is %d and service_change_burst is %d", e.RatePerS, e.Burst)
}

// ServiceChangeTooLarge refuses a batch with more changes than the bucket can
// ever hold, so waiting would never admit it.
type ServiceChangeTooLarge struct {
	Count int
	Burst int64
}

func (e *ServiceChangeTooLarge) Error() string {
	return fmt.Sprintf("a batch of %d changes is larger than service_change_burst, which is %d; send smaller batches or raise the setting", e.Count, e.Burst)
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
	if err != nil || auth.ServiceID != serviceID {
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
	var state string
	var generation int64
	err = tx.QueryRowContext(ctx, `SELECT g.runtime_state,s.generation FROM plugin_service_current_sessions c JOIN plugin_service_sessions s ON s.session_id=c.session_id AND s.service_id=c.service_id JOIN plugin_service_generations g ON g.service_id=c.service_id WHERE c.service_id=? AND c.session_id=?`, auth.ServiceID, auth.Session.ID).Scan(&state, &generation)
	if errors.Is(err, sql.ErrNoRows) || generation != auth.Generation {
		return ServiceChangesResult{}, ErrServiceChangeFence
	}
	if err != nil {
		return ServiceChangesResult{}, err
	}
	if state != "ready" {
		return ServiceChangesResult{}, ErrServiceNotReady
	}
	// Validate quota against the post-batch register before applying anything.
	for typ, declaration := range byType {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM service_resources WHERE service_id=? AND resource_type=? AND generation=? AND retired=0`, auth.ServiceID, typ, generation).Scan(&active); err != nil {
			return ServiceChangesResult{}, err
		}
		for _, c := range request.Changes {
			if c.ResourceType == typ {
				var exists int
				_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM service_resources WHERE service_id=? AND resource_type=? AND resource_id=? AND generation=? AND retired=0`, auth.ServiceID, typ, c.ResourceID, generation).Scan(&exists)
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
		var oldGeneration, oldRevision int64
		err := tx.QueryRowContext(ctx, `SELECT generation,revision FROM service_resources WHERE service_id=? AND resource_type=? AND resource_id=?`, auth.ServiceID, change.ResourceType, change.ResourceID).Scan(&oldGeneration, &oldRevision)
		if err == nil && oldGeneration == generation && change.Revision <= oldRevision {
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
		_, err = tx.ExecContext(ctx, `INSERT INTO service_resources(service_id,resource_type,resource_id,generation,revision,tombstone,retired,sequence,updated_at_us) VALUES(?,?,?,?,?,?,0,?,?) ON CONFLICT(service_id,resource_type,resource_id) DO UPDATE SET generation=excluded.generation,revision=excluded.revision,tombstone=excluded.tombstone,retired=0,sequence=excluded.sequence,updated_at_us=excluded.updated_at_us`, auth.ServiceID, change.ResourceType, change.ResourceID, generation, change.Revision, change.Tombstone, sequence, repository.now().UTC().UnixMicro())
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
	var state string
	if err := tx.QueryRowContext(ctx, `SELECT runtime_state FROM plugin_service_generations WHERE service_id=? AND generation=?`, auth.ServiceID, auth.Generation).Scan(&state); err != nil {
		return ErrServiceChangeFence
	}
	if state == "ready" {
		return nil
	}
	first := state == "starting"
	seq, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.runtime.updated", "ready")
	if err != nil {
		return err
	}
	if first {
		if _, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.resources.reset", ""); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service_resources SET retired=1 WHERE service_id=? AND generation<?`, auth.ServiceID, auth.Generation); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_generations SET runtime_state='ready',runtime_state_sequence=? WHERE service_id=? AND generation=?`, seq, auth.ServiceID, auth.Generation); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	repository.notifyCommandEventCommitted()
	return nil
}

func (repository *ProjectRepository) recordRuntimeState(ctx context.Context, serviceID string, generation int64, state string) error {
	repository.mu.Lock()
	defer repository.mu.Unlock()
	tx, err := repository.store.BeginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	var currentGeneration int64
	var currentState string
	if err := tx.QueryRowContext(ctx, `SELECT generation,runtime_state FROM plugin_service_generations WHERE service_id=?`, serviceID).Scan(&currentGeneration, &currentState); err != nil {
		return err
	}
	if currentGeneration != generation {
		return nil
	}
	if currentState == state {
		return nil
	}
	auth := ServiceSession{ServiceID: serviceID, Generation: generation}
	seq, err := repository.appendLifecycleEvent(ctx, tx, auth, "service.runtime.updated", state)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plugin_service_generations SET runtime_state=?,runtime_state_sequence=? WHERE service_id=? AND generation=?`, state, seq, serviceID, generation); err != nil {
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
	_, err = tx.ExecContext(ctx, `INSERT INTO durable_events(sequence,event_id,event_type,schema_version,committed_at_us,actor_role,affected_entity_type,affected_entity_id,operation,target_service_id,service_generation,lifecycle_state,payload_json) VALUES(?,?,?,1,?,'system','service',?,?,?, ?,?, '{}')`, seq, id, eventType, repository.now().UTC().UnixMicro(), auth.ServiceID, eventType, auth.ServiceID, auth.Generation, lifecycle)
	if err != nil {
		return 0, fmt.Errorf("append lifecycle event: %w", err)
	}
	return seq, nil
}
