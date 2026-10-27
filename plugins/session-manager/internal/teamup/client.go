package teamup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/localapi"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/protocol/limits"
)

const (
	maximumResponseBytes = 1 << 20
	requestTimeout       = 15 * time.Second
)

// ResponseError preserves the bounded public error identity needed for safe
// command-result recovery while keeping all other API failures visible.
type ResponseError struct {
	Status  int
	Code    string
	Message string
	// Report is the receipt a 409 resource_conflict carries when, and only
	// when, the core recorded a conflict for the request's report key.
	Report *ReportReceipt
}

// ReportReceipt names a report key and how the core applied it.
type ReportReceipt struct {
	ReportKey   string `json:"report_key"`
	Application string `json:"application"`
}

// recordedConflict reports whether err is the core's 409 resource_conflict
// carrying this key with application conflict_recorded. Every other 409
// refusal has no receipt and acknowledges nothing.
func recordedConflict(err error, key string) bool {
	var refusal *ResponseError
	return errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Code == "resource_conflict" &&
		refusal.Report != nil && refusal.Report.ReportKey == key && refusal.Report.Application == "conflict_recorded"
}

func (failure *ResponseError) Error() string {
	if failure.Code == "" {
		return fmt.Sprintf("Teamup API returned HTTP %d", failure.Status)
	}
	return fmt.Sprintf("Teamup API returned HTTP %d: %s: %s", failure.Status, failure.Code, failure.Message)
}

// PublishedOperation is the runtime-selected subset of the manifest catalog.
type PublishedOperation struct {
	ID             string   `json:"id"`
	Version        int      `json:"version"`
	AllowedCallers []string `json:"allowed_callers"`
}

// Command is the service-facing immutable dispatch document. Caller
// idempotency keys are intentionally enforced and retained only by the core.
type Command struct {
	CreationSequence int64           `json:"creation_sequence"`
	ID               string          `json:"command_id"`
	ServiceID        string          `json:"service_id"`
	OperationID      string          `json:"operation_id"`
	OperationVersion int             `json:"operation_version"`
	Destructive      bool            `json:"destructive"`
	Arguments        json.RawMessage `json:"arguments"`
	RequesterRole    string          `json:"requester_role"`
	RequesterMember  string          `json:"requester_member_id,omitempty"`
	CorrelationID    string          `json:"correlation_id,omitempty"`
	State            string          `json:"state"`
	Revision         int64           `json:"revision"`
	CreatedAt        string          `json:"created_at"`
	UpdatedAt        string          `json:"updated_at"`
	DispatchedAt     string          `json:"dispatched_at,omitempty"`
	TerminalAt       string          `json:"terminal_at,omitempty"`
	TerminalCode     string          `json:"terminal_code,omitempty"`
	TerminalSummary  string          `json:"terminal_summary,omitempty"`
	Result           json.RawMessage `json:"result,omitempty"`
	// EffectAuthority is the core's effect authority issued at dispatch:
	// the command's identity and its effect epoch. It is absent from a core
	// that issues none, and for never-dispatched work.
	EffectAuthority *EffectAuthority `json:"effect_authority,omitempty"`
}

// EffectAuthority is one command's core effect epoch.
type EffectAuthority struct {
	CommandID string `json:"command_id"`
	Epoch     int64  `json:"epoch"`
}

// Client is one bootstrap-bound public service client.
type Client struct {
	document Bootstrap
	http     *http.Client
}

// ServiceContext is the core's current enabled-service generation and the
// cumulative intentional-stop authority for this stable service identity.
//
// AgentsAfterServerRestart and LaunchPurpose are fixed when the session was
// issued. A core without them reports neither, which promotes nothing.
type ServiceContext struct {
	ServiceID                string `json:"service_id"`
	EnablementRevision       int64  `json:"enablement_revision"`
	IntentionalStopCount     int64  `json:"intentional_stop_count"`
	AgentsAfterServerRestart string `json:"agents_after_server_restart"`
	LaunchPurpose            string `json:"launch_purpose"`
	// Config is the room's current configuration, which follows the room, not
	// the launch. Absent when the room offers none.
	Config *PluginConfig `json:"config,omitempty"`
}

func (client *Client) ServiceContext(ctx context.Context) (ServiceContext, error) {
	var result ServiceContext
	if err := client.request(ctx, http.MethodGet, "/v1/session/service-context", nil, http.StatusOK, &result); err != nil {
		return ServiceContext{}, err
	}
	if result.ServiceID != client.document.ServiceID || result.EnablementRevision < 1 || result.IntentionalStopCount < 0 {
		return ServiceContext{}, errors.New("Teamup returned an invalid service context")
	}
	return result, nil
}

// ControlOwner is the exact native-writer claim, independent of MCP presence.
// Release callers retain this tuple rather than reading a newer acquisition.
type ControlOwner struct {
	ControlMode        string `json:"control_mode"`
	ServiceID          string `json:"service_id"`
	EnablementRevision int64  `json:"enablement_revision"`
	BindingID          string `json:"binding_id"`
	AcquisitionID      string `json:"acquisition_id"`
	Revision           int64  `json:"revision"`
}

type ControlOwnerResult struct {
	MemberID    string        `json:"member_id"`
	MemberEpoch *int64        `json:"member_epoch"`
	Owner       *ControlOwner `json:"owner"`
}

// ManagedContext is transient private connector bootstrap authority. It is
// never a profile, stored credential, prompt, or ordinary diagnostic payload.
type ManagedContext struct {
	SessionHandle    string              `json:"session_handle"`
	SubjectNamespace string              `json:"subject_namespace"`
	SubjectValue     string              `json:"subject_value"`
	Owner            ManagedContextOwner `json:"owner"`
}

// ManagedContextOwner is the exact claimed owner with the effect authority of
// the acquisition that claimed it. The core's bootstrap verifies the tuple
// against the persisted owner before it issues a managed session.
type ManagedContextOwner struct {
	ControlOwner
	EffectAuthority EffectAuthority `json:"effect_authority"`
}

func (client *Client) ManagedContext(namespace, subject string, owner ControlOwner, authority EffectAuthority) ManagedContext {
	return ManagedContext{SessionHandle: client.document.SessionHandle, SubjectNamespace: namespace, SubjectValue: subject,
		Owner: ManagedContextOwner{ControlOwner: owner, EffectAuthority: authority}}
}

type ClaimControlOwnerRequest struct {
	SubjectNamespace string  `json:"subject_namespace"`
	SubjectValue     string  `json:"subject_value"`
	DisplayName      string  `json:"display_name"`
	Description      *string `json:"description"`
	BindingID        string  `json:"binding_id"`
	AcquisitionID    string  `json:"acquisition_id"`
	ExpectedRevision int64   `json:"expected_revision"`
	// EffectAuthority is the acquiring command's authority; the core persists
	// it with the owner and compares it on every later attach.
	EffectAuthority EffectAuthority `json:"effect_authority"`
}

func (client *Client) InspectControlOwner(ctx context.Context, namespace, subject string) (ControlOwnerResult, error) {
	body, err := json.Marshal(map[string]string{"subject_namespace": namespace, "subject_value": subject})
	if err != nil {
		return ControlOwnerResult{}, err
	}
	return client.controlOwnerRequest(ctx, "inspect", body)
}

func (client *Client) ClaimControlOwner(ctx context.Context, request ClaimControlOwnerRequest) (ControlOwnerResult, error) {
	if request.ExpectedRevision < 0 || request.BindingID == "" || request.AcquisitionID == "" || !validEffectAuthority(request.EffectAuthority) {
		return ControlOwnerResult{}, errors.New("invalid native control claim")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return ControlOwnerResult{}, err
	}
	result, err := client.controlOwnerRequest(ctx, "claim", body)
	if err == nil && (result.Owner == nil || result.Owner.ControlMode != "managed" || result.Owner.ServiceID != client.document.ServiceID ||
		result.Owner.BindingID != request.BindingID || result.Owner.AcquisitionID != request.AcquisitionID || result.Owner.Revision != request.ExpectedRevision+1) {
		return ControlOwnerResult{}, errors.New("Teamup returned a different native control claim")
	}
	return result, err
}

func (client *Client) ReleaseControlOwner(ctx context.Context, memberID string, owner ControlOwner) (ControlOwnerResult, error) {
	body, err := json.Marshal(struct {
		MemberID           string `json:"member_id"`
		ServiceID          string `json:"service_id"`
		EnablementRevision int64  `json:"enablement_revision"`
		BindingID          string `json:"binding_id"`
		AcquisitionID      string `json:"acquisition_id"`
		Revision           int64  `json:"revision"`
	}{memberID, owner.ServiceID, owner.EnablementRevision, owner.BindingID, owner.AcquisitionID, owner.Revision})
	if err != nil {
		return ControlOwnerResult{}, err
	}
	result, err := client.controlOwnerRequest(ctx, "release", body)
	if err == nil && (result.MemberID != memberID || result.Owner == nil || result.Owner.ControlMode != "byoc" || result.Owner.ServiceID != owner.ServiceID ||
		result.Owner.EnablementRevision != owner.EnablementRevision || result.Owner.BindingID != owner.BindingID || result.Owner.AcquisitionID != owner.AcquisitionID || result.Owner.Revision != owner.Revision) {
		return ControlOwnerResult{}, errors.New("Teamup returned a different released native control claim")
	}
	return result, err
}

func (client *Client) controlOwnerRequest(ctx context.Context, action string, body []byte) (ControlOwnerResult, error) {
	var wire struct {
		MemberID    string          `json:"member_id"`
		MemberEpoch json.RawMessage `json:"member_epoch"`
		Owner       *ControlOwner   `json:"owner"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/managed/control-owners:"+action, body, http.StatusOK, &wire); err != nil {
		return ControlOwnerResult{}, err
	}
	var epoch *int64
	if len(wire.MemberEpoch) == 0 || json.Unmarshal(wire.MemberEpoch, &epoch) != nil ||
		(wire.MemberID == "") != (epoch == nil) || (epoch != nil && *epoch < 1) {
		return ControlOwnerResult{}, errors.New("Teamup returned an invalid member epoch")
	}
	result := ControlOwnerResult{MemberID: wire.MemberID, MemberEpoch: epoch, Owner: wire.Owner}
	if result.Owner != nil && (result.MemberID == "" || (result.Owner.ControlMode != "managed" && result.Owner.ControlMode != "byoc") ||
		result.Owner.ServiceID == "" || result.Owner.EnablementRevision < 1 || result.Owner.BindingID == "" || result.Owner.AcquisitionID == "" || result.Owner.Revision < 1) {
		return ControlOwnerResult{}, errors.New("Teamup returned an invalid native control owner")
	}
	return result, nil
}

// DeliveryFence is the core's durable native-delivery admission state for
// one managed room member.
type DeliveryFence struct {
	MemberID       string `json:"member_id"`
	State          string `json:"state"`
	Revision       int64  `json:"revision"`
	OperationToken string `json:"operation_token,omitempty"`
}

type deliveryFenceEnvelope struct {
	Fence DeliveryFence `json:"fence"`
}

func (client *Client) DeliveryFence(ctx context.Context, memberID string) (DeliveryFence, error) {
	var result deliveryFenceEnvelope
	err := client.request(ctx, http.MethodGet, memberFencePath(memberID, "/delivery-fence"), nil, http.StatusOK, &result)
	if err != nil {
		return DeliveryFence{}, err
	}
	return result.Fence, validateDeliveryFence(memberID, result.Fence)
}

func (client *Client) FenceDeliveries(ctx context.Context, memberID string, expectedRevision int64, token string) (DeliveryFence, error) {
	return client.changeDeliveryFence(ctx, memberID, "fence-deliveries", expectedRevision, token)
}

func (client *Client) ReleaseDeliveries(ctx context.Context, memberID string, expectedRevision int64, token string) (DeliveryFence, error) {
	return client.changeDeliveryFence(ctx, memberID, "release-deliveries", expectedRevision, token)
}

// RecoverDeliveries atomically replaces the original Pause fence, whether an
// ambiguous release is still pending or has already committed. Confirmation
// of the new token is a barrier against a delayed old release request.
func (client *Client) RecoverDeliveries(ctx context.Context, memberID string, originalRevision int64, originalToken, recoveryToken string) (DeliveryFence, error) {
	if originalRevision < 1 || originalToken == "" || recoveryToken == "" || originalToken == recoveryToken {
		return DeliveryFence{}, errors.New("invalid member recovery fence request")
	}
	body, err := json.Marshal(map[string]any{"expected_revision": originalRevision, "operation_token": originalToken, "recovery_token": recoveryToken})
	if err != nil {
		return DeliveryFence{}, err
	}
	var result deliveryFenceEnvelope
	err = client.request(ctx, http.MethodPost, memberFencePath(memberID, ":recover-deliveries"), body, http.StatusOK, &result)
	if err != nil {
		return DeliveryFence{}, err
	}
	return result.Fence, validateDeliveryFence(memberID, result.Fence)
}

func (client *Client) changeDeliveryFence(ctx context.Context, memberID, action string, expectedRevision int64, token string) (DeliveryFence, error) {
	if expectedRevision < 0 || token == "" {
		return DeliveryFence{}, errors.New("invalid member delivery fence request")
	}
	body, err := json.Marshal(map[string]any{"expected_revision": expectedRevision, "operation_token": token})
	if err != nil {
		return DeliveryFence{}, err
	}
	var result deliveryFenceEnvelope
	err = client.request(ctx, http.MethodPost, memberFencePath(memberID, ":"+action), body, http.StatusOK, &result)
	if err != nil {
		return DeliveryFence{}, err
	}
	return result.Fence, validateDeliveryFence(memberID, result.Fence)
}

func memberFencePath(memberID, suffix string) string {
	return "/v1/members/" + url.PathEscape(memberID) + suffix
}

func validateDeliveryFence(memberID string, fence DeliveryFence) error {
	if fence.MemberID != memberID || fence.Revision < 0 || (fence.State != "released" && fence.State != "fenced") {
		return errors.New("Teamup API returned an invalid member delivery fence")
	}
	return nil
}

// NewClient connects only to the project-local Unix socket from bootstrap.
func NewClient(document Bootstrap) (*Client, error) {
	if err := document.Validate(); err != nil {
		return nil, err
	}
	return &Client{document: document, http: localapi.NewHTTPClient(document.SocketPath)}, nil
}

// responseLimit is the largest response the client reads: the general bound,
// or the largest command a message of the configured size can make, whichever
// is greater.
func (client *Client) responseLimit() int64 {
	return max(int64(maximumResponseBytes), operations.MessageArgumentsBytes(client.document.MaxMessageBytes))
}

func (client *Client) Close() {
	if client != nil && client.http != nil {
		client.http.CloseIdleConnections()
	}
}

// Publish refreshes service health and advertises only implemented operations.
func (client *Client) Publish(ctx context.Context, ready bool, operations []PublishedOperation) error {
	if operations == nil {
		operations = []PublishedOperation{}
	}
	body, err := json.Marshal(struct {
		Ready      bool                 `json:"ready"`
		Operations []PublishedOperation `json:"operations"`
	}{ready, operations})
	if err != nil {
		return err
	}
	return client.request(ctx, http.MethodPost,
		"/v1/services/"+url.PathEscape(client.document.ServiceID)+":health-and-operations", body, http.StatusOK, nil)
}

// Claim atomically receives at most one previously undispatched command.
func (client *Client) Claim(ctx context.Context) (*Command, error) {
	var envelope struct {
		Command Command `json:"command"`
	}
	status, err := client.do(ctx, http.MethodPost, "/v1/service-commands:claim", nil, &envelope)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK || envelope.Command.ID == "" || envelope.Command.ServiceID != client.document.ServiceID ||
		(envelope.Command.RequesterRole != "operator" && envelope.Command.RequesterRole != "coordinator") || envelope.Command.State != "dispatched" {
		return nil, fmt.Errorf("claim command returned invalid status or document")
	}
	return &envelope.Command, nil
}

// Report is one command result report (core wire §7): an ordinary terminal
// or a later reconciliation proof, under a stable manager-generated key and
// the command's captured effect authority.
type Report struct {
	Key, Kind       string
	EffectAuthority *EffectAuthority
	Outcome         string
	Result          any
	Code, Summary   string
	Evidence        json.RawMessage
	// Obligation names the cancel's cleanup obligation and its successor hold;
	// it belongs to a cancellation report and to no other kind.
	Obligation *ObligationHandover
}

// ErrReportTooLarge is returned, without sending anything, for a report whose result is over the result limit or whose
// request body is over the limit the room reads; no resend of that body can succeed.
var ErrReportTooLarge = errors.New("report request is larger than the room accepts")

// ReportResult posts a report and returns the core's application of it
// (applied, duplicate, late_evidence or conflict_recorded). A 200 receipt for
// the same key acknowledges it, and so does a 409 resource_conflict that
// carries the same key with application conflict_recorded. A bare 409 to an
// ordinary report is sent once more as a reconciliation under a derived key.
// Every other answer is an error and leaves the report pending.
func (client *Client) ReportResult(ctx context.Context, commandID string, report Report) (string, error) {
	if commandID == "" || strings.Contains(commandID, "/") || report.Key == "" || (report.Kind != "ordinary" && report.Kind != "reconciliation" && report.Kind != "recovery" && report.Kind != "cancellation") {
		return "", errors.New("invalid command report")
	}
	if (report.Kind == "cancellation") != (report.Obligation != nil) || (report.Kind == "cancellation" && (report.Outcome != "cancelled" || report.EffectAuthority == nil)) {
		return "", errors.New("invalid command report")
	}
	if report.Kind == "recovery" {
		return client.reportRecoveryResult(ctx, commandID, report)
	}
	application, err := client.postCommandReport(ctx, commandID, report)
	if err == nil {
		return application, nil
	}
	// Only a 409 that carries this report's key acknowledges it, as a recorded
	// mismatch. Every other refusal leaves the report pending.
	if recordedConflict(err, report.Key) {
		return "conflict_recorded", nil
	}
	var refusal *ResponseError
	if report.Kind != "ordinary" || !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "resource_conflict" || refusal.Report != nil {
		return "", err
	}
	// A bare conflict to an ordinary report is the core refusing a report from
	// a session that is no longer the command's dispatch session. The same
	// proof is sent as a reconciliation under its own stable key, and that
	// report is acknowledged only by its own matching receipt.
	twin := report
	twin.Key, twin.Kind = reconciliationTwinKey(commandID), "reconciliation"
	application, twinErr := client.postCommandReport(ctx, commandID, twin)
	if twinErr == nil {
		return application, nil
	}
	if recordedConflict(twinErr, twin.Key) {
		return "conflict_recorded", nil
	}
	return "", twinErr
}

// reconciliationTwinKey is the stable key under which an ordinary proof that
// the dispatching session could not deliver is sent by a later session.
func reconciliationTwinKey(commandID string) string { return "rpt_rcn_" + commandID }

// postCommandReport posts one command report and returns the core's
// application of it. Only a 200 receipt for the same key acknowledges it.
func (client *Client) postCommandReport(ctx context.Context, commandID string, report Report) (string, error) {
	body := map[string]any{"outcome": report.Outcome, "report_key": report.Key, "kind": report.Kind}
	if report.EffectAuthority != nil {
		body["effect_authority"] = report.EffectAuthority
	}
	switch report.Outcome {
	case "succeeded":
		// The room measures the result's own JSON, not the request around it, against the result limit.
		result, err := json.Marshal(report.Result)
		if err != nil {
			return "", err
		}
		if len(result) > limits.MaxServiceCommandJSONBytes {
			return "", ErrReportTooLarge
		}
		body["result"] = report.Result
	case "failed", "outcome_unknown":
		body["failure_code"], body["failure_summary"] = report.Code, report.Summary
	case "cancelled":
		body["obligation"] = report.Obligation
	default:
		return "", errors.New("invalid command report outcome")
	}
	if len(report.Evidence) != 0 {
		body["evidence"] = report.Evidence
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	if len(encoded) > limits.MaxServiceCommandReportRequestBytes {
		return "", ErrReportTooLarge
	}
	var receipt struct {
		Report struct {
			ReportKey   string `json:"report_key"`
			Application string `json:"application"`
		} `json:"report"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/service-commands/"+url.PathEscape(commandID)+":report-result", encoded, http.StatusOK, &receipt); err != nil {
		return "", err
	}
	switch receipt.Report.Application {
	case "applied", "duplicate", "late_evidence", "conflict_recorded":
	default:
		return "", errors.New("Teamup returned an unrecognized report application")
	}
	if receipt.Report.ReportKey != report.Key {
		return "", errors.New("Teamup acknowledged a different report")
	}
	return receipt.Report.Application, nil
}

func (client *Client) request(ctx context.Context, method, path string, body []byte, wanted int, target any) error {
	status, err := client.do(ctx, method, path, body, target)
	if err != nil {
		return err
	}
	if status != wanted {
		return fmt.Errorf("Teamup API returned HTTP %d", status)
	}
	return nil
}

func (client *Client) do(ctx context.Context, method, path string, body []byte, target any) (int, error) {
	if client == nil || client.http == nil {
		return 0, errors.New("Teamup client is not initialized")
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// Every manager request is passive: it never starts the server or keeps
	// it up. Work holds are the manager's only lifetime signal.
	request, err := localapi.NewRequest(requestCtx, client.document.SessionHandle, method, path, body,
		map[string]string{intentHeader: intentPassive})
	if err != nil {
		return 0, err
	}
	response, err := client.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	limit := client.responseLimit()
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return 0, err
	}
	if int64(len(data)) > limit {
		return 0, errors.New("Teamup API response exceeds size limit")
	}
	if response.StatusCode == http.StatusNoContent {
		if len(data) != 0 {
			return 0, errors.New("Teamup API returned a body with 204")
		}
		return response.StatusCode, nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		failure := &ResponseError{Status: response.StatusCode}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Report *ReportReceipt `json:"report"`
		}
		if json.Unmarshal(data, &envelope) == nil {
			failure.Code = envelope.Error.Code
			failure.Message = envelope.Error.Message
			failure.Report = envelope.Report
		}
		return 0, failure
	}
	if target != nil {
		decoder := json.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(target); err != nil {
			return 0, fmt.Errorf("decode Teamup API response: %w", err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return 0, errors.New("decode Teamup API response: trailing JSON data")
		}
	}
	return response.StatusCode, nil
}

// RecoveryAuthorityRequest registers the manager's own automatic-recovery
// journal as an effect creator (core wire, recovery authorities). It is made
// after the recovery journal and its reservation hold are committed and
// before any native or room effect.
type RecoveryAuthorityRequest struct {
	CommandID       string                 `json:"command_id"`
	BindingID       string                 `json:"binding_id"`
	BindingRevision int64                  `json:"binding_revision"`
	MemberID        string                 `json:"member_id"`
	MemberEpoch     int64                  `json:"member_epoch"`
	SourceOwner     ControlOwner           `json:"source_owner"`
	ServiceContext  RecoveryServiceContext `json:"service_context"`
	HoldID          string                 `json:"hold_id"`
}

// RecoveryServiceContext is the service lifetime the recovery was reserved in.
type RecoveryServiceContext struct {
	ServiceID            string `json:"service_id"`
	EnablementRevision   int64  `json:"enablement_revision"`
	IntentionalStopCount int64  `json:"intentional_stop_count"`
}

// RegisterRecoveryAuthority returns the recovery's effect authority. A replay
// answers the original registration; only an active authority may be used, so
// any other state is an error rather than a usable epoch.
func (client *Client) RegisterRecoveryAuthority(ctx context.Context, request RecoveryAuthorityRequest) (EffectAuthority, error) {
	if !validRecoveryID(request.CommandID) || request.BindingID == "" || request.BindingRevision < 1 || request.MemberEpoch < 1 ||
		!memberIDPattern.MatchString(request.MemberID) || request.SourceOwner.ControlMode != "byoc" || request.SourceOwner.Revision < 1 ||
		request.ServiceContext.ServiceID != client.document.ServiceID || request.ServiceContext.EnablementRevision < 1 ||
		request.ServiceContext.IntentionalStopCount < 0 || request.HoldID != "res:"+request.CommandID {
		return EffectAuthority{}, errors.New("invalid recovery authority registration")
	}
	body, err := json.Marshal(request)
	if err != nil {
		return EffectAuthority{}, err
	}
	var wire struct {
		EffectAuthority EffectAuthority `json:"effect_authority"`
		State           string          `json:"state"`
		Replayed        *bool           `json:"replayed"`
	}
	status, err := client.do(ctx, http.MethodPost, "/v1/managed/recovery-authorities:register", body, &wire)
	if err != nil {
		return EffectAuthority{}, err
	}
	if (status != http.StatusCreated && status != http.StatusOK) || wire.Replayed == nil || (status == http.StatusCreated) == *wire.Replayed ||
		wire.EffectAuthority.CommandID != request.CommandID || wire.EffectAuthority.Epoch < 1 {
		return EffectAuthority{}, errors.New("Teamup returned an invalid recovery authority")
	}
	if wire.State != "active" {
		return EffectAuthority{}, fmt.Errorf("Teamup recovery authority is %s, not active", wire.State)
	}
	return wire.EffectAuthority, nil
}

func validRecoveryID(commandID string) bool {
	return strings.HasPrefix(commandID, "cmd_manager_recovery_") && validEffectAuthority(EffectAuthority{CommandID: commandID, Epoch: 1})
}

// reportRecoveryResult reports a recovery creator's outcome on its own
// finalizer route. The report states the attempt's outcome; the answer's state
// is the authority's current state and may differ.
func (client *Client) reportRecoveryResult(ctx context.Context, commandID string, report Report) (string, error) {
	if !validRecoveryID(commandID) || report.EffectAuthority == nil || report.EffectAuthority.CommandID != commandID || report.EffectAuthority.Epoch < 1 {
		return "", errors.New("invalid recovery report")
	}
	body := map[string]any{"report_key": report.Key, "effect_authority": report.EffectAuthority, "state": report.Outcome, "result": nil, "failure": nil}
	switch report.Outcome {
	case "succeeded":
		body["result"] = report.Result
	case "failed", "outcome_unknown":
		body["failure"] = map[string]string{"code": report.Code, "summary": report.Summary}
	default:
		return "", errors.New("invalid recovery report outcome")
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	var receipt struct {
		EffectAuthority EffectAuthority `json:"effect_authority"`
		State           string          `json:"state"`
		Report          struct {
			ReportKey   string `json:"report_key"`
			Application string `json:"application"`
		} `json:"report"`
	}
	if err := client.request(ctx, http.MethodPost, "/v1/managed/recovery-authorities/"+url.PathEscape(commandID)+":report-result", encoded, http.StatusOK, &receipt); err != nil {
		return "", err
	}
	switch receipt.Report.Application {
	case "applied", "duplicate", "late_evidence", "conflict_recorded":
	default:
		return "", errors.New("Teamup returned an unrecognized recovery report application")
	}
	if receipt.Report.ReportKey != report.Key || receipt.EffectAuthority != *report.EffectAuthority {
		return "", errors.New("Teamup acknowledged a different recovery report")
	}
	return receipt.Report.Application, nil
}

// MemberDisplayName reads a room member's current display name. The core
// answers any enabled service, so the manager can name the author of a direct
// message in its header.
func (client *Client) MemberDisplayName(ctx context.Context, memberID string) (string, error) {
	var member struct {
		DisplayName string `json:"display_name"`
	}
	if err := client.request(ctx, http.MethodGet, memberFencePath(memberID, ""), nil, http.StatusOK, &member); err != nil {
		return "", err
	}
	if member.DisplayName == "" {
		return "", errors.New("the member has no display name")
	}
	return member.DisplayName, nil
}
