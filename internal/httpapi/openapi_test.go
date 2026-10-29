package httpapi

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/protocol/eventtypes"
)

func TestOpenAPIArtifactIsMachineReadableAndMatchesImplementedRoutes(t *testing.T) {
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectDuplicateObjectNames(data); err != nil {
		t.Fatalf("OpenAPI contains duplicate object names: %v", err)
	}
	var document struct {
		OpenAPI string                     `json:"openapi"`
		Paths   map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("invalid OpenAPI JSON: %v", err)
	}
	if document.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI version=%q", document.OpenAPI)
	}
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	var checkRefs func(any) error
	checkRefs = func(value any) error {
		switch value := value.(type) {
		case map[string]any:
			if ref, ok := value["$ref"].(string); ok {
				if !strings.HasPrefix(ref, "#/") || resolveJSONPointer(root, ref[2:]) == nil {
					return fmt.Errorf("dangling or external reference %q", ref)
				}
			}
			for _, child := range value {
				if err := checkRefs(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := checkRefs(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := checkRefs(root); err != nil {
		t.Fatal(err)
	}
	expected := map[string][]string{
		"/v1/workers":                                                 {"post"},
		"/v1/workers/{member_id}/commands":                            {"post", "get"},
		"/v1/hosts/self/commands":                                     {"get"},
		"/v1/hosts/self/commands/{command_id}:result":                 {"post"},
		"/v1/hosts":                                                   {"get"},
		"/v1/hosts/self":                                              {"put"},
		"/v1/hosts/self/workers/{member_id}":                          {"put"},
		"/v1/members/{member_id}/client-record":                       {"get", "put"},
		"/v1/members/{member_id}/messages":                            {"get"},
		"/v1/members/{member_id}/messages:summary":                    {"get"},
		"/v1/room/instructions":                                       {"get", "put"},
		"/v1/service-controls":                                        {"get"},
		"/v1/service-controls/{control_id}:consume":                   {"post"},
		"/v1/service-controls/{control_id}:report-result":             {"post"},
		"/v1/service-bindings/{binding_id}:retire":                    {"post"},
		"/v1/managed/control-owners:inspect":                          {"post"},
		"/v1/managed/control-owners:claim":                            {"post"},
		"/v1/managed/control-owners:release":                          {"post"},
		"/v1/managed/bindings:register":                               {"post"},
		"/v1/managed/recovery-authorities:register":                   {"post"},
		"/v1/managed/recovery-authorities/{command_id}:report-result": {"post"},
		"/v1/sessions/operator":                                       {"post"}, "/v1/sessions/agent": {"post"}, "/v1/sessions/agent:join": {"post"},
		"/v1/session:heartbeat": {"post"}, "/v1/session": {"delete"}, "/v1/session:leave": {"post"}, "/v1/members/{member_id}/dismissal": {"get"}, "/v1/members/{member_id}/room-actions": {"get"},
		"/v1/members": {"get"}, "/v1/members/{member_id}": {"get", "patch"},
		"/v1/members/{member_id}:dismiss":                {"post"},
		"/v1/members/{member_id}:detach-current-session": {"post"}, "/v1/members/{member_id}/profile": {"put"},
		"/v1/channels": {"get", "post"}, "/v1/channels/{channel_id}": {"get", "patch"},
		"/v1/channels/{channel_id}:archive": {"post"}, "/v1/channels/{channel_id}:delete": {"post"},
		"/v1/channels/{channel_id}/cohort":       {"get", "put"},
		"/v1/channels/{channel_id}/instructions": {"get", "put"},
		"/v1/messages":                           {"get", "post"}, "/v1/messages/{message_id}": {"get"},
		"/v1/messages/{message_id}/reactions":               {"get", "post", "delete"},
		"/v1/messages/{message_id}/question-batch:submit":   {"post"},
		"/v1/messages/{message_id}/question-batch:withdraw": {"post"},
		"/v1/members/{member_id}/question-batches":          {"get"},
		"/v1/operator/mentions-backfill":                    {"post"},
		"/v1/bridge/messages":                               {"post"},
		"/v1/members/{member_id}/delivery-fence":            {"get"},
		"/v1/members/{member_id}:fence-deliveries":          {"post"},
		"/v1/members/{member_id}:release-deliveries":        {"post"},
		"/v1/members/{member_id}:recover-deliveries":        {"post"},
		"/v1/members/{member_id}/inbox":                     {"get"},
		"/v1/members/{member_id}/inbox/summary":             {"get"},
		"/v1/members/{member_id}/inbox:acknowledge":         {"post"},
		"/v1/members/{member_id}/inbox:seen":                {"post"},
		"/v1/members/{member_id}/notices/{notice_id}":       {"get"},
		"/v1/project": {"get"}, "/v1/backup": {"post"}, "/v1/snapshot": {"get"},
		"/v1/attachments": {"get"}, "/v1/attachments/{attachment_id}": {"get", "delete"},
		"/v1/config": {"get"}, "/v1/config:reload": {"post"}, "/v1/config/{section}": {"put"}, "/v1/config/plugins/{plugin_id}": {"put"},
		"/v1/plugins": {"get"}, "/v1/plugins/{plugin_id}": {"get"},
		"/v1/plugins/{plugin_id}/enablement":              {"put"},
		"/v1/plugins/{plugin_id}:disable":                 {"post"},
		"/v1/plugins/{plugin_id}:stop":                    {"post"},
		"/v1/plugins/{plugin_id}:restart":                 {"post"},
		"/v1/services":                                    {"get"},
		"/v1/services/{service_id}":                       {"get"},
		"/v1/services/{service_id}:health-and-operations": {"post"},
		"/v1/services/{service_id}/commands":              {"post"},
		"/v1/services/{service_id}/changes":               {"post"},
		"/v1/service-commands":                            {"get"},
		"/v1/service-commands/{command_id}":               {"get"},
		"/v1/service-commands:claim":                      {"post"},
		"/v1/service-commands/{command_id}:cancel":        {"post"},
		"/v1/service-commands/{command_id}:abandon":       {"post"},
		"/v1/service-commands/{command_id}:record-cancel": {"post"},
		"/v1/service-commands/{command_id}:report-result": {"post"},
		"/v1/session/service-context":                     {"get"},
		"/v1/session/agent-status":                        {"put"}, "/v1/events": {"get"},
		"/v1/session/wake-reports":                       {"post"},
		"/v1/session/human-status":                       {"put"},
		"/v1/activity":                                   {"post"},
		"/v1/services/{service_id}/work-holds":           {"get"},
		"/v1/services/{service_id}/work-holds/{hold_id}": {"put", "delete"},
		"/health/live":                                   {"get"}, "/health/ready": {"get"},
	}
	if len(document.Paths) != len(expected) {
		t.Fatalf("artifact path count=%d want=%d", len(document.Paths), len(expected))
	}
	for path, methods := range expected {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(document.Paths[path], &item); err != nil {
			t.Fatalf("decode path %s: %v", path, err)
		}
		for _, method := range methods {
			if _, ok := item[method]; !ok {
				t.Errorf("artifact is missing %s %s", method, path)
			}
		}
		methodCount := 0
		for name := range item {
			switch name {
			case "get", "put", "post", "delete", "patch":
				methodCount++
			}
		}
		if methodCount != len(methods) {
			t.Errorf("artifact has unexpected method on %s: %v", path, item)
		}
	}
	for _, deferred := range []string{"/v1/messages/search"} {
		if _, ok := document.Paths[deferred]; ok {
			t.Errorf("artifact includes deferred route %s", deferred)
		}
	}

	rootObject := root.(map[string]any)
	if rootObject["x-teamup-client-unknown-response-fields"] != "ignore" {
		t.Fatal("OpenAPI does not declare additive response-field tolerance")
	}
	components := rootObject["components"].(map[string]any)
	schemas := components["schemas"].(map[string]any)
	for _, name := range []string{
		"ErrorDetails", "Reason", "Message", "ReadState", "Notice", "DeliveryClosedNotice", "WakeHealthNotice", "InboxPage", "InboxSummary",
		"AcknowledgeResponse", "MailboxWake", "WakeReportRequest", "WakeHealth", "BridgeSource", "BridgeMessageCreateRequest", "MessageAdmissionResponse",
		"PublicDurableEvent", "PluginStatus", "PluginMutationResponse", "EnabledService",
		"PublishedOperation", "ServiceOperation", "ServicePublicationRequest", "ServicePublication", "ServiceContext", "ServiceView",
		"ServiceChange", "ServiceChangesRequest", "ServiceChangeResult", "ServiceChangesResponse",
		"ServiceCommand", "ServiceCommandSubmitRequest", "ServiceCommandResponse",
		"ServiceCommandAdmissionResponse", "ServiceCommandPage", "ServiceCommandAbandonRequest", "ServiceCommandAbandonResponse",
		"ServiceCommandCancelObligation", "ServiceCommandCancelRecordRequest", "ServiceCommandCancelRecordResult", "ServiceCommandReportReceipt", "ServiceCommandReportResponse",
		"RoomActionSent", "RoomActionAcknowledged", "RoomActionsPage", "ManagedDeliveryFence", "ManagedFenceResponse", "WorkHold", "WorkHoldPage", "EffectAuthority", "RecoveryServiceContext", "RecoveryAuthorityRegistration", "RecoveryAuthorityResult", "RecoveryAuthorityReportRequest", "RecoveryAuthorityReportResult",
		"ServiceControlOptions", "ServiceControl", "ServiceControlPage", "ServiceControlConsumed", "ServiceControlHandover",
		"ControlCleanupSubject", "ControlCleanupLink", "ControlCleanupReport", "ControlCleanupReceipt", "ControlCleanupReported", "ControlCleanupRecordedConflict", "BindingRetirement", "BindingRetirementResult",
	} {
		schema, ok := schemas[name].(map[string]any)
		if !ok || schema["additionalProperties"] != false {
			t.Errorf("new fixed schema %s is missing additionalProperties:false", name)
		}
	}
	serviceContextSchema := schemas["ServiceContext"].(map[string]any)
	serviceContextProperties := serviceContextSchema["properties"].(map[string]any)
	serviceContextRequired := serviceContextSchema["required"].([]any)
	// Five required lifecycle fields, plus the optional configuration the room
	// hands the plugin (P2 D2).
	if _, hasConfig := serviceContextProperties["config"]; len(serviceContextProperties) != 6 || !hasConfig || len(serviceContextRequired) != 5 || containsJSONText(serviceContextRequired, "config") {
		t.Fatalf("ServiceContext must expose its five required lifecycle fields and the optional config: %#v", serviceContextSchema)
	}
	for _, name := range []string{"service_id", "service_generation", "enablement_revision", "intentional_stop_count", "launch_purpose"} {
		if _, ok := serviceContextProperties[name]; !ok || !containsJSONText(serviceContextRequired, name) {
			t.Errorf("ServiceContext is missing required field %s: %#v", name, serviceContextSchema)
		}
	}
	reportSchema := schemas["ServiceCommandReportRequest"].(map[string]any)
	reportBranches, ok := reportSchema["oneOf"].([]any)
	if !ok || len(reportBranches) != 3 {
		t.Fatalf("service report schema is not a three-branch union: %#v", reportSchema)
	}
	for index, value := range reportBranches {
		branch, ok := value.(map[string]any)
		if !ok || branch["additionalProperties"] != false {
			t.Errorf("service report branch %d is not closed: %#v", index, value)
		}
	}
	messageSchema := schemas["Message"].(map[string]any)
	messageRequired, _ := messageSchema["required"].([]any)
	if !containsJSONText(messageRequired, "source") {
		t.Errorf("Message.source is not required: %#v", messageRequired)
	}
	sourceSchema, _ := messageSchema["properties"].(map[string]any)["source"].(map[string]any)
	if branches, _ := sourceSchema["anyOf"].([]any); len(branches) != 2 {
		t.Errorf("Message.source is not the bridge-or-null union: %#v", sourceSchema)
	}
	eventType := schemas["PublicDurableEvent"].(map[string]any)["properties"].(map[string]any)["event_type"].(map[string]any)
	events := map[string]bool{}
	for _, value := range eventType["enum"].([]any) {
		events[value.(string)] = true
	}
	errorCodes := map[string]bool{}
	errorEnum := schemas["Error"].(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
	for _, value := range errorEnum {
		errorCodes[value.(string)] = true
	}
	for _, code := range []string{
		"invalid_request", "unauthenticated", "forbidden", "not_found", "method_not_allowed",
		"idempotency_conflict", "revision_conflict", "member_already_online", "member_dismissed", "not_a_member",
		"stale_session", "channel_archived", "resource_conflict",
		"plugin_unavailable", "plugin_incompatible", "service_unavailable",
		"rate_limited", "teamup_updated", "batch_too_large", "content_too_large", "server_stopping", "internal_error", "storage_unavailable",
		"not_admitted_draining", "hold_released",
		"cleanup_hold_required", "control_not_consumed", "binding_not_retired", "binding_retired", "control_result_conflict", "native_deletion_unsupported",
	} {
		if !errorCodes[code] {
			t.Errorf("Error.code enum is missing HTTP literal %s", code)
		}
	}
	wantEvents := eventtypes.Names()
	gotEvents := make([]string, 0, len(events))
	for event := range events {
		gotEvents = append(gotEvents, event)
	}
	sort.Strings(gotEvents)
	if !reflect.DeepEqual(gotEvents, wantEvents) {
		t.Errorf("PublicDurableEvent.event_type enum=%v, source registry=%v", gotEvents, wantEvents)
	}
	paths := rootObject["paths"].(map[string]any)
	for path, item := range paths {
		if !strings.HasPrefix(path, "/v1/") {
			continue
		}
		parameters, _ := item.(map[string]any)["parameters"].([]any)
		found := false
		for _, parameter := range parameters {
			if reference, _ := parameter.(map[string]any)["$ref"].(string); reference == "#/components/parameters/TeamupIntent" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s does not declare the Teamup-Intent header", path)
		}
	}
	questionSubmit := paths["/v1/messages/{message_id}/question-batch:submit"].(map[string]any)["post"].(map[string]any)["responses"].(map[string]any)
	if _, ok := questionSubmit["429"]; ok {
		t.Error("question-batch:submit documents a rate limit, but the room no longer limits sends")
	}
	for _, endpoint := range []string{"/v1/messages", "/v1/bridge/messages"} {
		operation := paths[endpoint].(map[string]any)["post"].(map[string]any)
		responses := operation["responses"].(map[string]any)
		if _, ok := responses["429"]; ok {
			t.Errorf("%s documents a rate limit, but the room no longer limits sends", endpoint)
		}
		if endpoint != "/v1/messages" {
			if _, ok := responses["409"]; !ok {
				t.Errorf("%s does not document delivery conflict errors", endpoint)
			}
		}
	}
}

func TestOpenAPIEntityCollectionsHaveNoLifetimeCeiling(t *testing.T) {
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"components/schemas/LiveSnapshot/properties/members",
		"components/schemas/Cohort/properties/member_ids",
		"components/schemas/Snapshot/properties/members",
		"components/schemas/Snapshot/properties/channels",
		"components/schemas/Snapshot/properties/cohorts",
		"components/schemas/Snapshot/properties/instructions",
		// A13 D6: service_change_burst is the only batch bound, so the schema promises no fixed cap.
		"components/schemas/ServiceChangesRequest/properties/changes",
		// One result per change, so the response carries no fixed cap either.
		"components/schemas/ServiceChangesResponse/properties/results",
	} {
		collection, ok := resolveJSONPointer(root, path).(map[string]any)
		if !ok {
			t.Fatalf("missing collection schema %s", path)
		}
		if ceiling, bounded := collection["maxItems"]; bounded {
			t.Fatalf("entity collection %s still promises maxItems=%v", path, ceiling)
		}
	}
}

func resolveJSONPointer(root any, pointer string) any {
	value := root
	for _, segment := range strings.Split(pointer, "/") {
		segment = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
		object, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value, ok = object[segment]
		if !ok {
			return nil
		}
	}
	return value
}

func containsJSONText(values []any, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func TestOpenAPIConfigSchemasAreClosedAndCarryTheErrorCodes(t *testing.T) {
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	schemas := root["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"ConfigEntry", "ConfigDocument", "ConfigReloadResult", "ConfigWrite", "ConfigWriteResult", "ConfigInvalid"} {
		if schema := schemas[name].(map[string]any); schema["additionalProperties"] != false {
			t.Errorf("%s is not closed: %#v", name, schema)
		}
	}
	errorCodes := schemas["Error"].(map[string]any)["properties"].(map[string]any)["error"].(map[string]any)["properties"].(map[string]any)["code"].(map[string]any)["enum"].([]any)
	for _, want := range []string{"config_unavailable", "config_edited", "config_stale"} {
		found := false
		for _, code := range errorCodes {
			if code == want {
				found = true
			}
		}
		if !found {
			t.Errorf("Error code enum misses %s", want)
		}
	}
}

// F3: every bootstrap and join response states the room's protocol and its
// minimum, and a teamup_updated refusal carries both in its details.
func TestOpenAPIBootstrapResponsesStateTheRoomProtocol(t *testing.T) {
	data, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var root any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"BootstrapResponse", "AgentBootstrapResponse", "AgentJoinResponse"} {
		schema, ok := resolveJSONPointer(root, "components/schemas/"+name).(map[string]any)
		if !ok {
			t.Fatalf("missing schema %s", name)
		}
		properties, _ := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]any)
		for _, field := range []string{"connector_protocol", "min_connector_protocol"} {
			if _, present := properties[field]; !present {
				t.Errorf("%s does not declare %s", name, field)
			}
			if !containsJSONText(required, field) {
				t.Errorf("%s does not require %s", name, field)
			}
		}
	}
	details, _ := resolveJSONPointer(root, "components/schemas/ErrorDetails/properties").(map[string]any)
	for _, field := range []string{"connector_protocol", "min_connector_protocol"} {
		declared, present := details[field].(map[string]any)
		if !present {
			t.Errorf("ErrorDetails does not declare %s", field)
			continue
		}
		// A refusal states the ROOM's protocol and minimum, which are at least 1;
		// the request field (minimum 0) is a different thing.
		if declared["minimum"] != float64(1) || declared["maximum"] != nil {
			t.Errorf("ErrorDetails.%s must be the room's value (minimum 1, no request maximum): %v", field, declared)
		}
	}
	for _, name := range []string{"AgentBootstrapRequest", "AgentJoinRequest"} {
		field, _ := resolveJSONPointer(root, "components/schemas/"+name+"/properties/connector_protocol").(map[string]any)
		if _, exact := field["const"]; exact || field["minimum"] != float64(0) || field["maximum"] != float64(9007199254740991) {
			t.Errorf("%s still pins connector_protocol to one value: %v", name, field)
		}
	}
}
