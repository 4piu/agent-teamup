package teamup

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

var validBootstrap = fmt.Sprintf(`{
  "protocol_version":1,
  "project_id":"prj_0123456789abcdefghjkmnpqrs",
  "socket_path":"@teamup-v1-u%d-prj_0123456789abcdefghjkmnpqrs",
  "plugin_id":"teamup.session-manager",
  "service_id":"svc_0123456789abcdefghjkmnpqrs",
  "permissions":["service.publish","service.commands"],
  "config_path":"/tmp/manager.json",
  "session_handle":"opaque-secret",
  "expires_at":"2030-01-02T03:04:05Z",
  "heartbeat_interval_ms":1000
}`, os.Geteuid())

func TestDecodeBootstrap(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	if document.PluginID != "teamup.session-manager" || document.HeartbeatIntervalMS != 1000 {
		t.Fatalf("bootstrap = %#v", document)
	}
}

func TestDecodeBootstrapRejectsUnknownAndMissingPermission(t *testing.T) {
	for name, document := range map[string]string{
		"unknown":    strings.Replace(validBootstrap, `"heartbeat_interval_ms":1000`, `"heartbeat_interval_ms":1000,"extra":true`, 1),
		"permission": strings.Replace(validBootstrap, `"service.publish","service.commands"`, `"service.publish"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeBootstrap(strings.NewReader(document)); err == nil {
				t.Fatal("DecodeBootstrap accepted invalid document")
			}
		})
	}
}
