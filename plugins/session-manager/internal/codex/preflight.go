package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const (
	maximumModelPages           = 128
	maximumModels               = 128
	maximumReasoningEfforts     = 8
	maximumModelCursorBytes     = 2 << 10
	maximumModelDisplayNameSize = 256
	maximumModelCatalogBytes    = 128 << 10
	teamupHookMatcher           = "^(startup|resume|clear|compact)$"
)

type PreflightCode string

const (
	PreflightSetupRequired PreflightCode = "setup_required"
	PreflightAuthRequired  PreflightCode = "auth_required"
)

// PreflightError is a definite, user-actionable adapter rejection. Transport,
// RPC, and malformed native responses remain ControllerError values so callers
// cannot accidentally turn unknown provider failures into setup advice.
type PreflightError struct {
	Code    PreflightCode
	Summary string
}

func (e *PreflightError) Error() string { return string(e.Code) + ": " + e.Summary }

func AsPreflightError(err error) (*PreflightError, bool) {
	var target *PreflightError
	return target, errors.As(err, &target)
}

type PreflightOptions struct {
	CWD             string
	Model           string
	ReasoningEffort string
}

// PreflightObservation contains only evidence safe to persist. In particular,
// it never exposes the provider account identifier returned by App Server.
type PreflightObservation struct {
	HookTrusted    bool
	AccountContext string
	ModelAvailable bool
}

// Preflight verifies all structured native prerequisites which can be checked
// without creating, resuming, or prompting a conversation.
func (c *Controller) Preflight(ctx context.Context, options PreflightOptions) (PreflightObservation, error) {
	if err := validateCanonicalDirectory(options.CWD); err != nil {
		return PreflightObservation{}, errors.New("preflight cwd must be canonical and absolute")
	}
	if (options.Model != "" && !validBounded(options.Model, 128)) || (options.ReasoningEffort != "" && !validBounded(options.ReasoningEffort, 64)) || (options.Model == "") != (options.ReasoningEffort == "") {
		return PreflightObservation{}, errors.New("preflight settings must be a valid explicit pair or native defaults")
	}
	if err := c.verifyTeamupHook(ctx, options.CWD); err != nil {
		return PreflightObservation{}, err
	}
	accountContext, err := c.readAccountContext(ctx)
	if err != nil {
		return PreflightObservation{}, err
	}
	if options.Model != "" {
		if err = c.verifyModel(ctx, options.Model, options.ReasoningEffort); err != nil {
			return PreflightObservation{}, err
		}
	}
	return PreflightObservation{HookTrusted: true, AccountContext: accountContext, ModelAvailable: options.Model != ""}, nil
}

type hookListResponse struct {
	Data []struct {
		CWD    string `json:"cwd"`
		Errors []struct {
			Message string `json:"message"`
			Path    string `json:"path"`
		} `json:"errors"`
		Warnings []string `json:"warnings"`
		Hooks    []struct {
			Key         string  `json:"key"`
			CurrentHash string  `json:"currentHash"`
			Enabled     bool    `json:"enabled"`
			EventName   string  `json:"eventName"`
			HandlerType string  `json:"handlerType"`
			Server      string  `json:"server"`
			Tool        string  `json:"tool"`
			Matcher     *string `json:"matcher"`
			Source      string  `json:"source"`
			SourcePath  string  `json:"sourcePath"`
			TrustStatus string  `json:"trustStatus"`
		} `json:"hooks"`
	} `json:"data"`
}

// TeamupHookObservation is the exact read-only native hook identity a human
// reviews before granting trust. Teamup never writes that trust in production.
type TeamupHookObservation struct {
	Key         string
	CurrentHash string
	Enabled     bool
	TrustStatus string
}

// InspectTeamupHook returns the one structurally exact project hook without
// requiring it to be trusted. It exists so diagnostics and guarded disposable
// conformance can inspect the same identity used by Preflight.
func (c *Controller) InspectTeamupHook(ctx context.Context, cwd string) (TeamupHookObservation, error) {
	if err := validateCanonicalDirectory(cwd); err != nil {
		return TeamupHookObservation{}, errors.New("hook inspection cwd must be canonical and absolute")
	}
	var response hookListResponse
	if err := c.call(ctx, "hooks/list", map[string]any{"cwds": []string{cwd}}, &response, false); err != nil {
		return TeamupHookObservation{}, err
	}
	expectedPath := filepath.Join(cwd, ".codex", "hooks.json")
	matches := make([]TeamupHookObservation, 0, 1)
	for _, entry := range response.Data {
		if entry.CWD != cwd {
			continue
		}
		if len(entry.Errors) != 0 {
			return TeamupHookObservation{}, &PreflightError{Code: PreflightSetupRequired, Summary: "Codex reported an invalid project hook configuration"}
		}
		for _, hook := range entry.Hooks {
			if hook.EventName != "sessionStart" || hook.HandlerType != "mcpTool" || hook.Server != "teamup" || hook.Tool != "attach" {
				continue
			}
			if hook.Source != "project" || hook.SourcePath != expectedPath || hook.Matcher == nil || *hook.Matcher != teamupHookMatcher || !validBounded(hook.Key, 4096) || !validBounded(hook.CurrentHash, 1024) || !validBounded(hook.TrustStatus, 64) {
				return TeamupHookObservation{}, &PreflightError{Code: PreflightSetupRequired, Summary: "Codex reported an invalid Teamup SessionStart hook identity"}
			}
			matches = append(matches, TeamupHookObservation{Key: hook.Key, CurrentHash: hook.CurrentHash, Enabled: hook.Enabled, TrustStatus: hook.TrustStatus})
		}
	}
	if len(matches) != 1 {
		return TeamupHookObservation{}, &PreflightError{Code: PreflightSetupRequired, Summary: "install exactly one Teamup SessionStart hook for this project"}
	}
	return matches[0], nil
}

func (c *Controller) verifyTeamupHook(ctx context.Context, cwd string) error {
	hook, err := c.InspectTeamupHook(ctx, cwd)
	if err != nil {
		return err
	}
	if !hook.Enabled || hook.TrustStatus != "trusted" {
		return &PreflightError{Code: PreflightSetupRequired, Summary: "install and explicitly trust the Teamup SessionStart hook for this project"}
	}
	return nil
}

type accountReadResponse struct {
	RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	Account            json.RawMessage `json:"account"`
}

func (r accountReadResponse) hasAccount() bool {
	return len(r.Account) != 0 && string(r.Account) != "null"
}

func (c *Controller) readAccount(ctx context.Context) (accountReadResponse, error) {
	var response accountReadResponse
	err := c.call(ctx, "account/read", map[string]any{"refreshToken": false}, &response, false)
	return response, err
}

// SignedOut reports whether the app server requires an account and has none.
func (c *Controller) SignedOut(ctx context.Context) (bool, error) {
	response, err := c.readAccount(ctx)
	return response.RequiresOpenAIAuth && !response.hasAccount(), err
}

func (c *Controller) readAccountContext(ctx context.Context) (string, error) {
	response, err := c.readAccount(ctx)
	if err != nil {
		return "", err
	}
	if !response.hasAccount() {
		if response.RequiresOpenAIAuth {
			return "", &PreflightError{Code: PreflightAuthRequired, Summary: "Codex requires a provider login"}
		}
		return fingerprintAccount(struct {
			Type string `json:"type"`
		}{Type: "external"})
	}
	var account struct {
		Type                        string  `json:"type"`
		Email                       *string `json:"email"`
		PlanType                    string  `json:"planType"`
		UsesCodexManagedCredentials bool    `json:"usesCodexManagedCredentials"`
	}
	if err := json.Unmarshal(response.Account, &account); err != nil {
		return "", &ControllerError{Kind: ErrorProtocol, Method: "account/read", Message: "invalid account response", Cause: err}
	}
	var canonical any
	switch account.Type {
	case "apiKey":
		canonical = struct {
			Type string `json:"type"`
		}{account.Type}
	case "chatgpt":
		if account.PlanType == "" {
			return "", &ControllerError{Kind: ErrorProtocol, Method: "account/read", Message: "incomplete ChatGPT account response"}
		}
		canonical = struct {
			Type     string  `json:"type"`
			Email    *string `json:"email"`
			PlanType string  `json:"plan_type"`
		}{account.Type, account.Email, account.PlanType}
	case "amazonBedrock":
		canonical = struct {
			Type        string `json:"type"`
			ManagedCred bool   `json:"managed_credentials"`
		}{account.Type, account.UsesCodexManagedCredentials}
	default:
		return "", &ControllerError{Kind: ErrorProtocol, Method: "account/read", Message: "unknown account type"}
	}
	return fingerprintAccount(canonical)
}

// AccountContext returns only the redacted fingerprint used to detect a
// process-global provider account change. It never exposes the native account
// identifier or credentials.
func (c *Controller) AccountContext(ctx context.Context) (string, error) {
	return c.readAccountContext(ctx)
}

func fingerprintAccount(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode account context: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type modelListResponse struct {
	Data []struct {
		ID                        string `json:"id"`
		Model                     string `json:"model"`
		DisplayName               string `json:"displayName"`
		Hidden                    bool   `json:"hidden"`
		DefaultReasoningEffort    string `json:"defaultReasoningEffort"`
		SupportedReasoningEfforts []struct {
			ReasoningEffort string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

// ListModels reads the complete live catalog with strict local bounds. Partial,
// duplicate, or malformed catalogs are rejected rather than exposed as a
// potentially unsafe configuration menu.
func (c *Controller) ListModels(ctx context.Context) ([]ModelOption, error) {
	var cursor *string
	seenCursors := make(map[string]struct{})
	seenIDs := make(map[string]struct{})
	seenModels := make(map[string]struct{})
	result := make([]ModelOption, 0)
	for page := 0; page < maximumModelPages; page++ {
		params := map[string]any{"includeHidden": true, "limit": 128}
		if cursor != nil {
			params["cursor"] = *cursor
		}
		var response modelListResponse
		if err := c.call(ctx, "model/list", params, &response, false); err != nil {
			return nil, err
		}
		if len(response.Data) > maximumModels-len(result) {
			return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "model catalog exceeds adapter bound"}
		}
		for _, model := range response.Data {
			if !validBounded(model.ID, 128) || !validBounded(model.Model, 128) || !validBounded(model.DisplayName, maximumModelDisplayNameSize) ||
				!validBounded(model.DefaultReasoningEffort, 64) || len(model.SupportedReasoningEfforts) == 0 ||
				len(model.SupportedReasoningEfforts) > maximumReasoningEfforts {
				return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "invalid model catalog entry"}
			}
			if _, duplicate := seenIDs[model.ID]; duplicate {
				return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "duplicate model catalog ID"}
			}
			seenIDs[model.ID] = struct{}{}
			if _, duplicate := seenModels[model.Model]; duplicate {
				return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "duplicate model catalog entry"}
			}
			seenModels[model.Model] = struct{}{}
			option := ModelOption{Model: model.Model, DisplayName: model.DisplayName, Hidden: model.Hidden, DefaultReasoningEffort: model.DefaultReasoningEffort}
			seenEfforts := make(map[string]struct{})
			defaultSeen := false
			for _, effortOption := range model.SupportedReasoningEfforts {
				if !validBounded(effortOption.ReasoningEffort, 64) {
					return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "invalid reasoning effort option"}
				}
				if _, duplicate := seenEfforts[effortOption.ReasoningEffort]; duplicate {
					return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "duplicate reasoning effort option"}
				}
				seenEfforts[effortOption.ReasoningEffort] = struct{}{}
				defaultSeen = defaultSeen || effortOption.ReasoningEffort == model.DefaultReasoningEffort
				option.ReasoningEfforts = append(option.ReasoningEfforts, effortOption.ReasoningEffort)
			}
			if !defaultSeen {
				return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "default reasoning effort is not supported"}
			}
			result = append(result, option)
		}
		if response.NextCursor == nil {
			return boundedModelResult(result)
		}
		if len(result) >= maximumModels {
			return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "model catalog exceeds adapter bound"}
		}
		if !validOpaqueCursor(*response.NextCursor) {
			return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "invalid pagination cursor"}
		}
		if _, exists := seenCursors[*response.NextCursor]; exists {
			return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "repeated pagination cursor"}
		}
		seenCursors[*response.NextCursor] = struct{}{}
		cursor = response.NextCursor
	}
	return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "model catalog pagination exceeds adapter bound"}
}

func boundedModelResult(models []ModelOption) ([]ModelOption, error) {
	encoded, err := json.Marshal(models)
	if err != nil {
		return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "model catalog could not be encoded", Cause: err}
	}
	if len(encoded) > maximumModelCatalogBytes {
		return nil, &ControllerError{Kind: ErrorProtocol, Method: "model/list", Message: "model catalog result exceeds adapter bound"}
	}
	return models, nil
}

func (c *Controller) verifyModel(ctx context.Context, wantedModel, wantedEffort string) error {
	models, err := c.ListModels(ctx)
	if err != nil {
		return err
	}
	modelSeen := false
	for _, model := range models {
		if model.Model != wantedModel {
			continue
		}
		modelSeen = true
		for _, effort := range model.ReasoningEfforts {
			if effort == wantedEffort {
				return nil
			}
		}
	}
	if modelSeen {
		return &PreflightError{Code: PreflightSetupRequired, Summary: "requested reasoning effort is unavailable for the selected model"}
	}
	return &PreflightError{Code: PreflightSetupRequired, Summary: "requested model is unavailable"}
}

func validOpaqueCursor(value string) bool {
	return value != "" && len(value) <= maximumModelCursorBytes && !strings.ContainsRune(value, 0)
}
