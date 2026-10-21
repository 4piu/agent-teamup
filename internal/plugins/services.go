package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

const (
	DefaultServiceHealthFreshness = 60 * time.Second
)

var (
	ErrServicePublicationInvalid = errors.New("invalid service health publication")
	ErrServicePublicationFence   = errors.New("service publication does not match the owned process")
)

type ServiceAvailability string

const (
	ServiceAvailabilityOffline        ServiceAvailability = "offline"
	ServiceAvailabilityAwaitingHealth ServiceAvailability = "awaiting_health"
	ServiceAvailabilityReady          ServiceAvailability = "ready"
	ServiceAvailabilityNotReady       ServiceAvailability = "not_ready"
	ServiceAvailabilityStale          ServiceAvailability = "stale"
)

// PublishedOperation is the only runtime-selected part of an operation. The
// server reconstructs descriptions, destructive flags, and schemas from the
// manifest snapshot used to activate the exact process generation.
type PublishedOperation struct {
	ID             string       `json:"id"`
	Version        int          `json:"version"`
	AllowedCallers []CallerRole `json:"allowed_callers"`
}

type ServicePublicationRequest struct {
	Ready      *bool                `json:"ready"`
	Operations []PublishedOperation `json:"operations"`
}

type ServicePublication struct {
	ServiceID        string      `json:"service_id"`
	PluginID         string      `json:"plugin_id"`
	Ready            bool        `json:"ready"`
	Operations       []Operation `json:"operations"`
	PublishedAt      time.Time   `json:"published_at"`
	FreshUntil       time.Time   `json:"fresh_until"`
	SessionExpiresAt time.Time   `json:"-"`
}

type ServiceView struct {
	ServiceID          string              `json:"service_id"`
	PluginID           string              `json:"plugin_id"`
	EnablementRevision int64               `json:"enablement_revision"`
	RuntimeState       RuntimeState        `json:"runtime_state"`
	Availability       ServiceAvailability `json:"availability"`
	Operations         []Operation         `json:"operations"`
	PublishedAt        *time.Time          `json:"published_at,omitempty"`
	FreshUntil         *time.Time          `json:"fresh_until,omitempty"`
	Fresh              bool                `json:"fresh"`
}

func (host *Host) PublishService(
	ctx context.Context,
	credential session.Credential,
	targetServiceID string,
	request ServicePublicationRequest,
) (ServicePublication, error) {
	authenticated, err := host.repository.AuthenticateService(ctx, credential)
	if err != nil {
		return ServicePublication{}, err
	}
	if authenticated.ServiceID != targetServiceID {
		return ServicePublication{}, ErrEnablementForbidden
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	process := host.processes[authenticated.PluginID]
	if process == nil || process.serviceID != authenticated.ServiceID || process.sessionID != authenticated.Session.ID {
		return ServicePublication{}, ErrServicePublicationFence
	}
	if process.state != RuntimeStarting && process.state != RuntimeRunning {
		return ServicePublication{}, ErrServicePublicationFence
	}
	operations, err := validatePublishedOperations(request, process.operations)
	if err != nil {
		return ServicePublication{}, err
	}
	if *request.Ready {
		published := map[string]int{}
		for _, operation := range operations {
			published[operation.ID] = operation.Version
		}
		for _, resource := range process.publishedResources {
			if published[resource.ReadOperation.OperationID] != resource.ReadOperation.OperationVersion {
				return ServicePublication{}, fmt.Errorf("%w: published resource read operation is missing", ErrPublishedReadMissing)
			}
		}
		if err := host.repository.markServiceReady(ctx, authenticated); err != nil {
			return ServicePublication{}, err
		}
	}
	now := host.now().UTC()
	publication := ServicePublication{
		ServiceID: process.serviceID, PluginID: process.pluginID, Ready: *request.Ready,
		Operations: operations, PublishedAt: now,
		FreshUntil:       now.Add(DefaultServiceHealthFreshness),
		SessionExpiresAt: authenticated.Session.ExpiresAt,
	}
	process.publication = &publication
	return cloneServicePublication(publication), nil
}

func validatePublishedOperations(request ServicePublicationRequest, declared []Operation) ([]Operation, error) {
	if request.Ready == nil {
		return nil, fmt.Errorf("%w: ready is required", ErrServicePublicationInvalid)
	}
	if request.Operations == nil || len(request.Operations) > len(declared) {
		return nil, fmt.Errorf("%w: operation list is missing or too large", ErrServicePublicationInvalid)
	}
	byID := make(map[string]Operation, len(declared))
	for _, operation := range declared {
		byID[operation.ID] = operation
	}
	seen := make(map[string]struct{}, len(request.Operations))
	result := make([]Operation, 0, len(request.Operations))
	for _, published := range request.Operations {
		if _, duplicate := seen[published.ID]; duplicate {
			return nil, fmt.Errorf("%w: duplicate operation", ErrServicePublicationInvalid)
		}
		seen[published.ID] = struct{}{}
		operation, present := byID[published.ID]
		if !present || operation.Version != published.Version || len(published.AllowedCallers) == 0 {
			return nil, fmt.Errorf("%w: operation is not declared", ErrServicePublicationInvalid)
		}
		allowed := make(map[CallerRole]struct{}, len(operation.AllowedCallers))
		for _, role := range operation.AllowedCallers {
			allowed[role] = struct{}{}
		}
		// The manifest is the authority on an operation's callers. A
		// publication may name a subset, never a caller it does not declare.
		callers := append([]CallerRole(nil), published.AllowedCallers...)
		sort.Slice(callers, func(left, right int) bool { return callers[left] < callers[right] })
		for index, role := range callers {
			if _, present := allowed[role]; !present || index > 0 && callers[index-1] == role {
				return nil, fmt.Errorf("%w: operation callers broaden the manifest", ErrServicePublicationInvalid)
			}
		}
		operation.AllowedCallers = callers
		result = append(result, operation)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].ID < result[right].ID })
	return cloneOperations(result), nil
}

func (host *Host) Services(ctx context.Context) ([]ServiceView, error) {
	statuses, err := host.repository.Statuses(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]ServiceView, 0)
	for _, status := range statuses {
		if status.Enabled && status.ComponentKind == ComponentService {
			views = append(views, host.serviceView(status.PluginID, status.ServiceID, status.EnablementRevision))
		}
	}
	return views, nil
}

func (host *Host) Service(ctx context.Context, serviceID string) (ServiceView, error) {
	statuses, err := host.repository.Statuses(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	for _, status := range statuses {
		if status.Enabled && status.ComponentKind == ComponentService && status.ServiceID == serviceID {
			return host.serviceView(status.PluginID, serviceID, status.EnablementRevision), nil
		}
	}
	return ServiceView{}, ErrEnablementNotFound
}

func (host *Host) serviceView(pluginID, serviceID string, enablementRevision int64) ServiceView {
	host.mu.Lock()
	defer host.mu.Unlock()
	view := ServiceView{
		ServiceID: serviceID, PluginID: pluginID, EnablementRevision: enablementRevision, RuntimeState: RuntimeNotStarted,
		Availability: ServiceAvailabilityOffline, Operations: []Operation{},
	}
	process := host.processes[pluginID]
	if process == nil || process.serviceID != serviceID {
		if prior, present := host.last[pluginID]; present && prior.ServiceID == serviceID {
			view.RuntimeState = prior.State
		}
		return view
	}
	view.RuntimeState = process.state
	if process.state != RuntimeStarting && process.state != RuntimeRunning {
		return view
	}
	if process.publication == nil {
		view.Availability = ServiceAvailabilityAwaitingHealth
		return view
	}
	publication := cloneServicePublication(*process.publication)
	view.Operations = publication.Operations
	view.PublishedAt, view.FreshUntil = &publication.PublishedAt, &publication.FreshUntil
	view.Fresh = host.now().UTC().Before(publication.FreshUntil)
	if !view.Fresh {
		view.Availability = ServiceAvailabilityStale
	} else if publication.Ready {
		view.Availability = ServiceAvailabilityReady
	} else {
		view.Availability = ServiceAvailabilityNotReady
	}
	return view
}

func cloneOperations(values []Operation) []Operation {
	result := make([]Operation, len(values))
	for index, value := range values {
		value.AllowedCallers = append([]CallerRole(nil), value.AllowedCallers...)
		value.InputSchema = append(json.RawMessage(nil), value.InputSchema...)
		value.ResultSchema = append(json.RawMessage(nil), value.ResultSchema...)
		result[index] = value
	}
	return result
}

func cloneServicePublication(value ServicePublication) ServicePublication {
	value.Operations = cloneOperations(value.Operations)
	return value
}
