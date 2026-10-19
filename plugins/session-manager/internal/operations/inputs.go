// Package operations defines the session manager's public command shapes.
// It depends on neither Teamup internals nor a native harness adapter.
package operations

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaximumArgumentsBytes = 64 << 10
	MaximumCursorBytes    = 2 << 10
	DefaultListLimit      = 50
	MaximumListLimit      = 100
	MaximumSafeInteger    = int64(9007199254740991)
)

var (
	profileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)
	bindingIDPattern = regexp.MustCompile(`^bnd_[A-Za-z0-9_-]{22,124}$`)
	commandIDPattern = regexp.MustCompile(`^cmd_[0-9a-hjkmnp-tv-z]{26}$`)
)

type SpawnInput struct {
	HarnessID       string  `json:"harness_id"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
	ProfileID       string  `json:"profile_id,omitempty"`
	MemberDetails
}

// MemberDetails seed the room member a new worker creates: what people see,
// not launch settings. They are optional; without them the member gets the
// default name and no description.
type MemberDetails struct {
	DisplayName *string `json:"display_name,omitempty"`
	Description *string `json:"description,omitempty"`
}

// The core's member limits (internal/httpapi validateDisplayMetadata),
// checked at admission so invalid details never start a worker.
const (
	maximumDisplayNameBytes = 128
	maximumDescriptionBytes = 4096
)

func (details MemberDetails) validate() error {
	if name := details.DisplayName; name != nil && (strings.TrimSpace(*name) == "" || len(*name) > maximumDisplayNameBytes || !utf8.ValidString(*name)) {
		return fmt.Errorf("display_name must be 1 to %d bytes of text", maximumDisplayNameBytes)
	}
	if description := details.Description; description != nil && (len(*description) > maximumDescriptionBytes || !utf8.ValidString(*description)) {
		return fmt.Errorf("description must be at most %d bytes of text", maximumDescriptionBytes)
	}
	return nil
}

type EnrollInput struct {
	HarnessID            string  `json:"harness_id"`
	Model                *string `json:"model,omitempty"`
	ReasoningEffort      *string `json:"reasoning_effort,omitempty"`
	ProfileID            string  `json:"profile_id,omitempty"`
	NativeConversationID string  `json:"native_conversation_id"`
	MemberDetails
}

type SpawnOptionsInput struct {
	HarnessID string `json:"harness_id,omitempty"`
}

// EnrollCandidatesInput asks for one page of existing native conversations
// that worker.enroll could adopt. Cursor is the previous page's next_cursor,
// sent back unchanged; its only bound is the arguments limit.
type EnrollCandidatesInput struct {
	HarnessID string  `json:"harness_id"`
	Cursor    *string `json:"cursor,omitempty"`
}

type ListInput struct {
	Limit  int     `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type ProcessesInput struct {
	BindingID string  `json:"binding_id"`
	Fresh     bool    `json:"fresh,omitempty"`
	Limit     int     `json:"limit,omitempty"`
	Cursor    *string `json:"cursor,omitempty"`
}

func DecodeProcesses(raw json.RawMessage) (ProcessesInput, string, error) {
	var input ProcessesInput
	if err := rejectNullFields(raw, "binding_id", "fresh", "limit", "cursor"); err != nil {
		return input, "", err
	}
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) || input.Limit < 0 || input.Limit > 200 || (input.Cursor != nil && (*input.Cursor == "" || len(*input.Cursor) > MaximumCursorBytes)) {
		return input, "", errors.New("process query is invalid")
	}
	return input, digest, nil
}

type InspectInput struct {
	BindingID       *string `json:"binding_id,omitempty"`
	OriginCommandID *string `json:"origin_command_id,omitempty"`
}

type MutationInput struct {
	BindingID        string `json:"binding_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

type ConfigureOptionsInput struct {
	BindingID string `json:"binding_id"`
}

type ConfigureInput struct {
	BindingID        string  `json:"binding_id"`
	ExpectedRevision int64   `json:"expected_revision"`
	Model            *string `json:"model,omitempty"`
	ReasoningEffort  *string `json:"reasoning_effort,omitempty"`
}

func ValidCommandID(value string) bool { return commandIDPattern.MatchString(value) }

func DecodeSpawn(raw json.RawMessage) (SpawnInput, string, error) {
	var input SpawnInput
	if err := rejectNullFields(raw, "model", "reasoning_effort", "profile_id", "display_name", "description"); err != nil {
		return input, "", err
	}
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if err := validateLaunch(input.HarnessID, input.Model, input.ReasoningEffort, input.ProfileID); err != nil {
		return input, "", err
	}
	if err := input.MemberDetails.validate(); err != nil {
		return input, "", err
	}
	return input, digest, nil
}

func DecodeEnroll(raw json.RawMessage) (EnrollInput, string, error) {
	var input EnrollInput
	if err := rejectNullFields(raw, "model", "reasoning_effort", "profile_id", "display_name", "description"); err != nil {
		return input, "", err
	}
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if err := validateLaunch(input.HarnessID, input.Model, input.ReasoningEffort, input.ProfileID); err != nil {
		return input, "", err
	}
	if err := input.MemberDetails.validate(); err != nil {
		return input, "", err
	}
	if !validNativeConversationID(input.NativeConversationID) {
		return input, "", errors.New("native_conversation_id is invalid")
	}
	return input, digest, nil
}

func validNativeConversationID(value string) bool {
	if value == "" || len(value) > 256 || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character < 0x21 || character == 0x7f || unicode.IsSpace(character) {
			return false
		}
	}
	return true
}

func DecodeSpawnOptions(raw json.RawMessage) (SpawnOptionsInput, string, error) {
	var input SpawnOptionsInput
	if err := rejectNullFields(raw, "harness_id"); err != nil {
		return input, "", err
	}
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if input.HarnessID != "" && !validHarnessID(input.HarnessID) {
		return input, "", errors.New("harness_id is invalid")
	}
	return input, digest, nil
}

func DecodeEnrollCandidates(raw json.RawMessage) (EnrollCandidatesInput, string, error) {
	var input EnrollCandidatesInput
	if err := rejectNullFields(raw, "cursor"); err != nil {
		return input, "", err
	}
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	// Only apps whose conversations can be listed (design D5): the manifest
	// advertises exactly these, so a client offers Adopt only for them.
	if input.HarnessID != "codex" && input.HarnessID != "copilot" && input.HarnessID != "opencode" {
		return input, "", errors.New("harness_id is invalid")
	}
	if input.Cursor != nil && *input.Cursor == "" {
		return input, "", errors.New("cursor is invalid")
	}
	return input, digest, nil
}

// EnrollCandidatesInputFits reports whether a next_cursor can be sent back
// as the next call's input within the arguments limit.
func EnrollCandidatesInputFits(harnessID, cursor string) bool {
	encoded, err := json.Marshal(EnrollCandidatesInput{HarnessID: harnessID, Cursor: &cursor})
	return err == nil && len(encoded) <= MaximumArgumentsBytes
}

func validateLaunch(harness string, model, effort *string, profile string) error {
	if !validHarnessID(harness) {
		return errors.New("harness_id is invalid")
	}
	if profile != "" && !profileIDPattern.MatchString(profile) {
		return errors.New("profile_id is invalid")
	}
	if model != nil && !validSetting(*model, 128) {
		return errors.New("model is invalid")
	}
	if effort != nil && !validSetting(*effort, 64) {
		return errors.New("reasoning_effort is invalid")
	}
	return nil
}

func validHarnessID(value string) bool {
	return value == "codex" || value == "claude" || value == "copilot" || value == "opencode"
}

func rejectNullFields(raw []byte, names ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return errors.New("arguments are invalid")
	}
	for _, name := range names {
		if value, present := fields[name]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("%s must not be null", name)
		}
	}
	return nil
}

func DecodeList(raw json.RawMessage) (ListInput, string, error) {
	var input ListInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if input.Limit == 0 {
		input.Limit = DefaultListLimit
	}
	if input.Limit < 1 || input.Limit > MaximumListLimit {
		return input, "", fmt.Errorf("limit must be between 1 and %d", MaximumListLimit)
	}
	if input.Cursor != nil && (len(*input.Cursor) == 0 || len(*input.Cursor) > MaximumCursorBytes) {
		return input, "", errors.New("cursor is invalid")
	}
	return input, digest, nil
}

func DecodeInspect(raw json.RawMessage) (InspectInput, string, error) {
	var input InspectInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if (input.BindingID == nil) == (input.OriginCommandID == nil) {
		return input, "", errors.New("exactly one binding_id or origin_command_id is required")
	}
	if input.BindingID != nil && !bindingIDPattern.MatchString(*input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if input.OriginCommandID != nil && !commandIDPattern.MatchString(*input.OriginCommandID) {
		return input, "", errors.New("origin_command_id is invalid")
	}
	return input, digest, nil
}

func DecodeMutation(raw json.RawMessage) (MutationInput, string, error) {
	var input MutationInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if input.ExpectedRevision < 1 || input.ExpectedRevision > MaximumSafeInteger {
		return input, "", errors.New("expected_revision is invalid")
	}
	return input, digest, nil
}

func DecodeConfigureOptions(raw json.RawMessage) (ConfigureOptionsInput, string, error) {
	var input ConfigureOptionsInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	return input, digest, nil
}

func DecodeConfigure(raw json.RawMessage) (ConfigureInput, string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ConfigureInput{}, "", errors.New("arguments are invalid")
	}
	for _, name := range []string{"model", "reasoning_effort"} {
		if value, present := fields[name]; present && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return ConfigureInput{}, "", fmt.Errorf("%s must not be null", name)
		}
	}
	var input ConfigureInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if input.ExpectedRevision < 1 || input.ExpectedRevision > MaximumSafeInteger {
		return input, "", errors.New("expected_revision is invalid")
	}
	if input.Model == nil && input.ReasoningEffort == nil {
		return input, "", errors.New("model or reasoning_effort is required")
	}
	if input.Model != nil && !validSetting(*input.Model, 128) {
		return input, "", errors.New("model is invalid")
	}
	if input.ReasoningEffort != nil && !validSetting(*input.ReasoningEffort, 64) {
		return input, "", errors.New("reasoning_effort is invalid")
	}
	return input, digest, nil
}

func validSetting(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && value == strings.TrimSpace(value) && !strings.ContainsRune(value, 0)
}

// EncodeCursor returns an opaque, versioned continuation cursor.
func EncodeCursor(after string) (string, error) {
	if !bindingIDPattern.MatchString(after) {
		return "", errors.New("cursor binding is invalid")
	}
	data, err := json.Marshal(struct {
		Version int    `json:"v"`
		After   string `json:"after"`
	}{1, after})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func DecodeCursor(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) > MaximumCursorBytes {
		return "", errors.New("cursor is too large")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(data) > MaximumCursorBytes {
		return "", errors.New("cursor is invalid")
	}
	var cursor struct {
		Version int    `json:"v"`
		After   string `json:"after"`
	}
	if _, err = decode(data, &cursor); err != nil || cursor.Version != 1 || !bindingIDPattern.MatchString(cursor.After) {
		return "", errors.New("cursor is invalid")
	}
	return cursor.After, nil
}

func decode(raw []byte, target any) (string, error) {
	return decodeWithin(raw, target, MaximumArgumentsBytes)
}

func decodeWithin(raw []byte, target any, limit int64) (string, error) {
	if len(raw) == 0 || int64(len(raw)) > limit {
		return "", fmt.Errorf("arguments must contain 1 to %d bytes", limit)
	}
	if err := rejectDuplicateNames(raw); err != nil {
		return "", fmt.Errorf("decode arguments: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return "", fmt.Errorf("decode arguments: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return "", errors.New("arguments contain trailing JSON")
	}
	var canonical any
	canonicalDecoder := json.NewDecoder(bytes.NewReader(raw))
	canonicalDecoder.UseNumber()
	if err := canonicalDecoder.Decode(&canonical); err != nil {
		return "", err
	}
	data, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func rejectDuplicateNames(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := scanValue(decoder); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing JSON")
	}
	return nil
}

func scanValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, composite := token.(json.Delim)
	if !composite {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			nameToken, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := nameToken.(string)
			if !ok {
				return errors.New("object field name is not a string")
			}
			if _, duplicate := seen[name]; duplicate {
				return fmt.Errorf("duplicate field %q", name)
			}
			seen[name] = struct{}{}
			if err := scanValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return errors.New("unterminated object")
		}
	case '[':
		for decoder.More() {
			if err := scanValue(decoder); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("unterminated array")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

// CancelInput names an unfinished spawn to cancel: its exact command and
// binding.
type CancelInput struct {
	BindingID string `json:"binding_id"`
	CommandID string `json:"command_id"`
}

func DecodeCancel(raw json.RawMessage) (CancelInput, string, error) {
	var input CancelInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if !commandIDPattern.MatchString(input.CommandID) {
		return input, "", errors.New("command_id is invalid")
	}
	return input, digest, nil
}

// CloseUnresolvedConfirmation is the exact confirmation worker.close-unresolved
// requires.
const CloseUnresolvedConfirmation = "close-unresolved"

var cleanupIDPattern = regexp.MustCompile(`^(ctl|res)_[A-Za-z0-9_-]{1,124}$`)

// CloseUnresolvedInput closes one exact cleanup item of an obligation
// revision as unresolved (P3b D9).
type CloseUnresolvedInput struct {
	ControlID  string `json:"control_id"`
	Revision   int64  `json:"revision"`
	ResourceID string `json:"resource_id"`
	Confirm    string `json:"confirm"`
}

func DecodeCloseUnresolved(raw json.RawMessage) (CloseUnresolvedInput, string, error) {
	var input CloseUnresolvedInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !cleanupIDPattern.MatchString(input.ControlID) || input.ControlID[:4] != "ctl_" {
		return input, "", errors.New("control_id is invalid")
	}
	if !cleanupIDPattern.MatchString(input.ResourceID) || input.ResourceID[:4] != "res_" {
		return input, "", errors.New("resource_id is invalid")
	}
	if input.Revision < 1 || input.Revision > MaximumSafeInteger {
		return input, "", errors.New("revision is invalid")
	}
	if input.Confirm != CloseUnresolvedConfirmation {
		return input, "", errors.New(`confirm must be "close-unresolved"`)
	}
	return input, digest, nil
}

// Archive and delete confirmations of worker.remove v2 (P3b B4).
const (
	ArchiveConversationConfirmation = "archive-conversation"
	DeleteConversationConfirmation  = "delete-conversation"
)

// RemoveInput is worker.remove v2: a removal with its conversation
// disposition, or, with confirm_upgrade, an upgrade of an earlier removal's
// kept conversation to archive or delete.
type RemoveInput struct {
	BindingID        string        `json:"binding_id"`
	ExpectedRevision int64         `json:"expected_revision"`
	Conversation     string        `json:"conversation"`
	Confirm          string        `json:"confirm,omitempty"`
	ConfirmUpgrade   *UpgradeInput `json:"confirm_upgrade,omitempty"`
}

// UpgradeInput names the exact removal revision and ownership revision an
// upgrade acts on.
type UpgradeInput struct {
	ControlID         string `json:"control_id"`
	Revision          int64  `json:"revision"`
	OwnershipRevision int64  `json:"ownership_revision"`
	// AcknowledgeExternalUse must be true: the operator acknowledges that the
	// released conversation may be in use outside Teamup and that delete is
	// irreversible. The request digest binds it.
	AcknowledgeExternalUse bool `json:"acknowledge_external_use"`
}

func DecodeRemove(raw json.RawMessage) (RemoveInput, string, error) {
	var input RemoveInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if input.ExpectedRevision < 1 || input.ExpectedRevision > MaximumSafeInteger {
		return input, "", errors.New("expected_revision is invalid")
	}
	switch input.Conversation {
	case "keep":
		if input.Confirm != "" || input.ConfirmUpgrade != nil {
			return input, "", errors.New("keep takes no confirmation")
		}
	case "archive", "delete":
		want := ArchiveConversationConfirmation
		if input.Conversation == "delete" {
			want = DeleteConversationConfirmation
		}
		if input.Confirm != want {
			return input, "", fmt.Errorf("confirm must be %q", want)
		}
	default:
		return input, "", errors.New("conversation must be keep, archive or delete")
	}
	if upgrade := input.ConfirmUpgrade; upgrade != nil {
		if !cleanupIDPattern.MatchString(upgrade.ControlID) || upgrade.ControlID[:4] != "ctl_" {
			return input, "", errors.New("confirm_upgrade.control_id is invalid")
		}
		if upgrade.Revision < 1 || upgrade.Revision > MaximumSafeInteger || upgrade.OwnershipRevision < 1 || upgrade.OwnershipRevision > MaximumSafeInteger {
			return input, "", errors.New("confirm_upgrade revisions are invalid")
		}
		if !upgrade.AcknowledgeExternalUse {
			return input, "", errors.New("confirm_upgrade.acknowledge_external_use must be true")
		}
	}
	return input, digest, nil
}

// TurnsInput asks for one page of a worker's turn log, newest first.
type TurnsInput struct {
	BindingID string  `json:"binding_id"`
	Limit     *int    `json:"limit,omitempty"`
	Cursor    *string `json:"cursor,omitempty"`
}

// ConversationInput asks for one page of a worker's merged conversation, newest
// first.
type ConversationInput struct {
	BindingID string  `json:"binding_id"`
	Limit     *int    `json:"limit,omitempty"`
	Cursor    *string `json:"cursor,omitempty"`
}

// ConversationItemInput names one item of one native turn, to read it whole.
type ConversationItemInput struct {
	BindingID string `json:"binding_id"`
	TurnKey   string `json:"turn_key"`
	ItemID    string `json:"item_id"`
}

const (
	// DefaultConversationLimit and MaximumConversationLimit bound a page of
	// turns (the measured read cost bound).
	DefaultConversationLimit = 20
	MaximumConversationLimit = 50
)

func decodePaged(raw json.RawMessage, target any, bindingID func() string, limit func() *int, cursor func() *string) error {
	if err := rejectNullFields(raw, "limit", "cursor"); err != nil {
		return err
	}
	if _, err := decode(raw, target); err != nil {
		return err
	}
	if !bindingIDPattern.MatchString(bindingID()) {
		return errors.New("binding_id is invalid")
	}
	if l := limit(); l != nil && (*l < 1 || *l > MaximumConversationLimit) {
		return fmt.Errorf("limit must be 1 to %d", MaximumConversationLimit)
	}
	if c := cursor(); c != nil && (*c == "" || len(*c) > MaximumCursorBytes) {
		return errors.New("cursor is invalid")
	}
	return nil
}

func DecodeTurns(raw json.RawMessage) (TurnsInput, string, error) {
	var input TurnsInput
	if err := decodePaged(raw, &input, func() string { return input.BindingID }, func() *int { return input.Limit }, func() *string { return input.Cursor }); err != nil {
		return input, "", err
	}
	return input, rawDigest(raw), nil
}

func DecodeConversation(raw json.RawMessage) (ConversationInput, string, error) {
	var input ConversationInput
	if err := decodePaged(raw, &input, func() string { return input.BindingID }, func() *int { return input.Limit }, func() *string { return input.Cursor }); err != nil {
		return input, "", err
	}
	return input, rawDigest(raw), nil
}

func DecodeConversationItem(raw json.RawMessage) (ConversationItemInput, string, error) {
	var input ConversationItemInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	for name, value := range map[string]string{"turn_key": input.TurnKey, "item_id": input.ItemID} {
		if value == "" || len(value) > 512 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return input, "", fmt.Errorf("%s is invalid", name)
		}
	}
	return input, digest, nil
}

func rawDigest(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// PageLimit is the limit a paged read asked for, or zero for the default.
func PageLimit(limit *int) int {
	if limit == nil {
		return 0
	}
	return *limit
}

// messageEnvelopeBytes is the room a direct message's other fields take in its
// arguments: two names and a binding ID, an idempotency key and the object.
const messageEnvelopeBytes = 1 << 10

// MessageArgumentsBytes is the most a direct message's canonical arguments can
// take when its text is at most maxText bytes: JSON writes a byte of text as
// at most six, plus the fixed fields.
func MessageArgumentsBytes(maxText int64) int64 {
	return 6*maxText + messageEnvelopeBytes
}

var (
	turnIDPattern        = regexp.MustCompile(`^trn_[0-9a-hjkmnp-tv-z]{26}$`)
	idempotencyKeyRegexp = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)
)

// MessageInput sends a direct message to a managed worker.
type MessageInput struct {
	BindingID      string `json:"binding_id"`
	Text           string `json:"text"`
	IdempotencyKey string `json:"idempotency_key"`
}

// MessageTurnInput names one direct message by its turn record: to cancel a
// waiting one, or to discard the kept text of an uncertain one.
type MessageTurnInput struct {
	TurnID string `json:"turn_id"`
}

// MessageResendInput sends an uncertain message's kept text again as a new one.
type MessageResendInput struct {
	TurnID         string `json:"turn_id"`
	IdempotencyKey string `json:"idempotency_key"`
}

// MessageSteerInput promotes the FIFO head into the active Codex turn, or
// starts it normally if that turn ended before the claim.
type MessageSteerInput struct {
	TurnID         string `json:"turn_id"`
	IdempotencyKey string `json:"idempotency_key"`
}

// DecodeMessage reads a direct message whose text may be up to maxText bytes.
func DecodeMessage(raw json.RawMessage, maxText int64) (MessageInput, string, error) {
	var input MessageInput
	digest, err := decodeWithin(raw, &input, MessageArgumentsBytes(maxText))
	if err != nil {
		return input, "", err
	}
	if !bindingIDPattern.MatchString(input.BindingID) {
		return input, "", errors.New("binding_id is invalid")
	}
	if input.Text == "" || int64(len(input.Text)) > maxText || !utf8.ValidString(input.Text) || strings.ContainsRune(input.Text, 0) {
		return input, "", fmt.Errorf("text must be 1 to %d bytes of text without NUL", maxText)
	}
	if !idempotencyKeyRegexp.MatchString(input.IdempotencyKey) {
		return input, "", errors.New("idempotency_key must be 1 to 128 URL-safe characters")
	}
	return input, digest, nil
}

func DecodeMessageTurn(raw json.RawMessage) (MessageTurnInput, string, error) {
	var input MessageTurnInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !turnIDPattern.MatchString(input.TurnID) {
		return input, "", errors.New("turn_id is invalid")
	}
	return input, digest, nil
}

func DecodeMessageResend(raw json.RawMessage) (MessageResendInput, string, error) {
	var input MessageResendInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !turnIDPattern.MatchString(input.TurnID) {
		return input, "", errors.New("turn_id is invalid")
	}
	if !idempotencyKeyRegexp.MatchString(input.IdempotencyKey) {
		return input, "", errors.New("idempotency_key must be 1 to 128 URL-safe characters")
	}
	return input, digest, nil
}

func DecodeMessageSteer(raw json.RawMessage) (MessageSteerInput, string, error) {
	var input MessageSteerInput
	digest, err := decode(raw, &input)
	if err != nil {
		return input, "", err
	}
	if !turnIDPattern.MatchString(input.TurnID) {
		return input, "", errors.New("turn_id is invalid")
	}
	if !idempotencyKeyRegexp.MatchString(input.IdempotencyKey) {
		return input, "", errors.New("idempotency_key must be 1 to 128 URL-safe characters")
	}
	return input, digest, nil
}
