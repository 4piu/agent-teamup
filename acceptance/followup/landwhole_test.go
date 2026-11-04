//go:build acceptance

package followup

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

const (
	landMessageGone = "was removed; a landed message is always shown whole; delete the key"
	landBatchGone   = "was removed; a landing holds as many whole messages as the app accepts, up to land_message_count; delete the key"
)

// LANDWHOLE A-4 (L-7): the two byte settings are refused wherever a person can
// set them, and a file that still carries either key gives its problem line
// without refusing the start.
func TestLandwholeA4RemovedKeysAreRefused(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	reasons := map[string]string{"land_message_bytes": landMessageGone, "land_batch_bytes": landBatchGone}
	for key, reason := range reasons {
		out, errOut, code := f.run("config", "set", key, "8192")
		if code == 0 || !strings.Contains(out+errOut, key+": "+reason) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: `config set %s 8192` is refused with %q: exit %d %q %q", key, reason, code, out, errOut)
		}
		var doc struct {
			Revision string `json:"revision"`
		}
		f.do(http.MethodGet, "/v1/config", owner, nil).decode(t, &doc)
		put := f.do(http.MethodPut, "/v1/config/settings", owner, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{key: 8192}})
		if put.Status != http.StatusUnprocessableEntity || !strings.Contains(string(put.Body), "settings.json: "+key+": "+reason) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: PUT settings %s is refused with the removal text: %d %s", key, put.Status, put.Body)
		}
	}
	// Files that still carry a key: the start is not refused and the problem line names the file, key and reason.
	member := ""
	for _, m := range f.members(owner) {
		if m.Kind == "human" {
			member = m.ID
		}
	}
	if member == "" {
		t.Fatal("fixture precondition: a member to carry an override file")
	}
	f.down()
	f.writeCfg("settings.json", fileWith(2, "normal_delay_ms", "5000", "land_message_bytes", "4096", "land_batch_bytes", "49152"))
	f.writeCfg(filepath.Join("members", member+".json"), memberJSON("land_batch_bytes", "262144", "land_message_bytes", "8192"))
	f.up()
	if f.socket() == "" {
		t.Fatal("LANDWHOLE_PRODUCT_FAILURE: a file with a removed key refused the start")
	}
	shown, errOut, _ := f.run("config", "show")
	logs := readLogs(filepath.Join(f.teamup(), "logs"))
	all := shown + errOut + logs
	for _, want := range []string{
		"settings.json: land_message_bytes: " + landMessageGone,
		"settings.json: land_batch_bytes: " + landBatchGone,
		"members/" + member + ".json: land_batch_bytes: " + landBatchGone,
		"members/" + member + ".json: land_message_bytes: " + landMessageGone,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: no problem line %q in `config show` or the logs", want)
		}
	}
}
