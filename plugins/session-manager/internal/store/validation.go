package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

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
	if !allowed(p.BindingState, "creating", "managed", "failed", "removing", "removed") || !allowed(p.ConversationState, "available", "unavailable", "unknown") || !allowed(p.ControllerState, "none", "starting", "ready", "stopping", "unknown") || !allowed(p.TurnState, "idle", "working", "unknown") || !allowed(p.AttachmentState, "offline", "pending", "online", "unknown") || !allowed(p.AvailabilityCode, "ready", "busy", "setup_required", "auth_required", "quota_exhausted", "provider_unavailable", "context_mismatch", "unverified", "unknown") {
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
	if failure := p.ClearRestartFailure; failure != nil && (!validText(failure.Code, 64) || !validText(failure.Detail, 1024)) {
		return errors.New("invalid clear restart failure text")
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
	case "worker.clear", "worker.compact":
		if b.BindingState != "managed" || b.MemberID == "" || b.TurnState != "idle" || (b.ControllerState != "ready" && b.ControllerState != "none") {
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
	case "worker.clear", "worker.compact":
		if p.ClearNativeLocator || p.NativeLocator != nil || p.BindingState != nil || p.RequestedSettings != nil {
			return ErrUnsafeState
		}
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
