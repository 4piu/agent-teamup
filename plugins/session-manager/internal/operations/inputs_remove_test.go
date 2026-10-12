package operations

import (
	"encoding/json"
	"testing"
)

// worker.remove v2: archive and delete need their exact confirmation, keep
// takes none, and an upgrade must acknowledge external use explicitly.
func TestDecodeRemoveConfirmations(t *testing.T) {
	const binding = `"binding_id":"bnd_0123456789abcdef0123456789abcdef","expected_revision":3`
	upgrade := `"confirm_upgrade":{"control_id":"ctl_0123456789abcdefghjkmnpqrs","revision":1,"ownership_revision":4`
	for name, body := range map[string]string{
		"keep":    `{` + binding + `,"conversation":"keep"}`,
		"delete":  `{` + binding + `,"conversation":"delete","confirm":"delete-conversation"}`,
		"upgrade": `{` + binding + `,"conversation":"delete","confirm":"delete-conversation",` + upgrade + `,"acknowledge_external_use":true}}`,
	} {
		if _, _, err := DecodeRemove(json.RawMessage(body)); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"delete without confirm":      `{` + binding + `,"conversation":"delete"}`,
		"archive with delete confirm": `{` + binding + `,"conversation":"archive","confirm":"delete-conversation"}`,
		"keep with confirm":           `{` + binding + `,"conversation":"keep","confirm":"delete-conversation"}`,
		"upgrade without ack":         `{` + binding + `,"conversation":"delete","confirm":"delete-conversation",` + upgrade + `}}`,
		"upgrade with false ack":      `{` + binding + `,"conversation":"delete","confirm":"delete-conversation",` + upgrade + `,"acknowledge_external_use":false}}`,
	} {
		if _, _, err := DecodeRemove(json.RawMessage(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
