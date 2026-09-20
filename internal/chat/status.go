package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxAgentMethods         = 32
	maxAgentStatusRequest   = 64 << 10
	maxAgentSchemaBytes     = 16 << 10
	maxAgentLabelBytes      = 128
	maxAgentDiagnosticBytes = 512
	maxAgentArgumentsBytes  = 32 << 10
)

var reasonCodePattern = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

type preparedAgentStatus struct {
	status          CurrentAgentStatus
	canonical       []byte
	compiledMethods map[string]compiledAgentMethod
}

func prepareAgentStatus(memberID string, request AgentStatusRequest, nowUTC time.Time, config LiveConfig) (preparedAgentStatus, error) {
	if request.Methods == nil {
		return preparedAgentStatus{}, fmt.Errorf("%w: methods array is required", ErrInvalidRequest)
	}
	if len(request.Methods) > maxAgentMethods {
		return preparedAgentStatus{}, fmt.Errorf("%w: at most %d agent methods are allowed", ErrInvalidRequest, maxAgentMethods)
	}
	methods := make([]AgentMethod, len(request.Methods))
	compiledMethods := make(map[string]compiledAgentMethod, len(request.Methods))
	seen := make(map[string]struct{}, len(request.Methods))
	for index, method := range request.Methods {
		if len(method.MethodID) < 3 || len(method.MethodID) > 200 || method.MethodID != strings.ToLower(method.MethodID) || !methodIDPattern.MatchString(method.MethodID) {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent method ID", ErrInvalidRequest)
		}
		if method.ContractVersion <= 0 {
			return preparedAgentStatus{}, fmt.Errorf("%w: agent method contract version must be positive", ErrInvalidRequest)
		}
		key := agentMethodKey(method.MethodID, method.ContractVersion)
		if _, duplicate := seen[key]; duplicate {
			return preparedAgentStatus{}, fmt.Errorf("%w: duplicate agent method ID/version", ErrInvalidRequest)
		}
		seen[key] = struct{}{}
		if !validBoundedText(method.DisplayLabel, maxAgentLabelBytes, true) {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent method display label", ErrInvalidRequest)
		}
		if !validBoundedText(method.SuccessBoundary, maxAgentDiagnosticBytes, true) {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent method success boundary", ErrInvalidRequest)
		}
		if method.MaximumArgumentsBytes < 1 || method.MaximumArgumentsBytes > maxAgentArgumentsBytes {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid maximum argument bytes", ErrInvalidRequest)
		}
		arguments, argumentsValidator, err := compileJSONSchema(method.ArgumentsSchema)
		if err != nil {
			return preparedAgentStatus{}, fmt.Errorf("%w: invalid arguments schema: %v", ErrInvalidRequest, err)
		}
		var result json.RawMessage
		var resultValidator schemaValidator
		if method.ResultSchema != nil {
			result, resultValidator, err = compileJSONSchema(method.ResultSchema)
			if err != nil {
				return preparedAgentStatus{}, fmt.Errorf("%w: invalid result schema: %v", ErrInvalidRequest, err)
			}
		}
		method.ArgumentsSchema = arguments
		method.ResultSchema = result
		methods[index] = method
		canonicalMethod, err := json.Marshal(method)
		if err != nil {
			return preparedAgentStatus{}, fmt.Errorf("canonicalize agent method: %w", err)
		}
		compiledMethods[key] = compiledAgentMethod{
			method: method, arguments: argumentsValidator, result: resultValidator,
			bytes: len(canonicalMethod),
		}
	}

	switch request.Availability.State {
	case "available", "degraded", "unavailable", "unknown":
	default:
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent availability", ErrInvalidRequest)
	}
	if request.Availability.ReasonCode != "" && !reasonCodePattern.MatchString(request.Availability.ReasonCode) {
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid availability reason code", ErrInvalidRequest)
	}
	if !validBoundedText(request.Availability.Summary, maxAgentDiagnosticBytes, false) {
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid availability summary", ErrInvalidRequest)
	}
	if request.Availability.EvidenceAt.IsZero() {
		return preparedAgentStatus{}, fmt.Errorf("%w: availability evidence time is required", ErrInvalidRequest)
	}
	evidenceAt := request.Availability.EvidenceAt.UTC()
	if evidenceAt.After(nowUTC.Add(config.EvidenceFutureSkew)) {
		return preparedAgentStatus{}, fmt.Errorf("%w: availability evidence time is too far in the future", ErrInvalidRequest)
	}
	var retryAt *time.Time
	if request.Availability.RetryAt != nil {
		normalized := request.Availability.RetryAt.UTC()
		if normalized.Before(evidenceAt) {
			return preparedAgentStatus{}, fmt.Errorf("%w: retry time precedes evidence", ErrInvalidRequest)
		}
		retryAt = &normalized
	}
	switch request.WorkState {
	case "idle", "working", "waiting", "unknown":
	default:
		return preparedAgentStatus{}, fmt.Errorf("%w: invalid agent work state", ErrInvalidRequest)
	}

	canonicalRequest := AgentStatusRequest{
		Methods: methods,
		Availability: AgentAvailability{
			State: request.Availability.State, ReasonCode: request.Availability.ReasonCode,
			Summary: request.Availability.Summary, EvidenceAt: evidenceAt, RetryAt: retryAt,
		},
		WorkState: request.WorkState,
	}
	requestJSON, err := json.Marshal(canonicalRequest)
	if err != nil {
		return preparedAgentStatus{}, fmt.Errorf("canonicalize agent status: %w", err)
	}
	if len(requestJSON) > maxAgentStatusRequest {
		return preparedAgentStatus{}, fmt.Errorf("%w: agent status exceeds %d bytes", ErrInvalidRequest, maxAgentStatusRequest)
	}
	freshUntil := nowUTC.Add(config.StatusFreshness)
	if evidenceFreshUntil := evidenceAt.Add(config.StatusFreshness); evidenceFreshUntil.Before(freshUntil) {
		freshUntil = evidenceFreshUntil
	}
	status := CurrentAgentStatus{
		MemberID: memberID, Methods: methods, Availability: canonicalRequest.Availability,
		WorkState: request.WorkState, PublishedAt: nowUTC, FreshUntil: freshUntil,
	}
	statusJSON, err := json.Marshal(status)
	if err != nil {
		return preparedAgentStatus{}, fmt.Errorf("canonicalize current agent status: %w", err)
	}
	return preparedAgentStatus{
		status: status, canonical: statusJSON, compiledMethods: compiledMethods,
	}, nil
}

func agentMethodKey(methodID string, contractVersion int64) string {
	return fmt.Sprintf("%s\x00%d", methodID, contractVersion)
}

func equalAgentMethodContract(first, second AgentMethod) bool {
	return first.MethodID == second.MethodID &&
		first.ContractVersion == second.ContractVersion &&
		first.DisplayLabel == second.DisplayLabel &&
		bytes.Equal(first.ArgumentsSchema, second.ArgumentsSchema) &&
		bytes.Equal(first.ResultSchema, second.ResultSchema) &&
		first.MaximumArgumentsBytes == second.MaximumArgumentsBytes &&
		first.SuccessBoundary == second.SuccessBoundary
}

func validBoundedText(value string, maximum int, required bool) bool {
	return utf8.ValidString(value) && len(value) <= maximum && (!required || len(value) > 0)
}
