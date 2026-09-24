package teamup

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func validBootstrapJSON() string {
	return fmt.Sprintf(`{"protocol_version":1,"project_id":"prj_00000000000000000000000000","socket_path":"@teamup-v1-u%d-prj_00000000000000000000000000","plugin_id":"teamup.discord-bridge","service_id":"svc_00000000000000000000000000","permissions":["service.publish","room.read","events.read","bridge.messages"],"config_path":"/tmp/bridge.json","session_handle":"secret-handle","expires_at":"%s","heartbeat_interval_ms":1000}`, os.Geteuid(), time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano))
}

func TestDecodeBootstrapStrictAndExactPermissions(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrapJSON()))
	if err != nil {
		t.Fatal(err)
	}
	if document.PluginID != PluginID || len(document.Permissions) != 4 {
		t.Fatalf("unexpected bootstrap: %#v", document)
	}
	for _, replacement := range [][2]string{
		{`"bridge.messages"]`, `"bridge.messages","service.commands"]`},
		{`,"bridge.messages"`, ``},
		{`"room.read"`, `"service.publish"`},
		{`"heartbeat_interval_ms":1000`, `"heartbeat_interval_ms":1000,"heartbeat_interval_ms":1000`},
		{`"session_handle":"secret-handle"`, `"session_handle":"secret-handle","extra":true`},
	} {
		if _, err := DecodeBootstrap(strings.NewReader(strings.Replace(validBootstrapJSON(), replacement[0], replacement[1], 1))); err == nil {
			t.Fatalf("accepted invalid bootstrap replacement %q", replacement)
		}
	}
}
