//go:build acceptance && p6one

package followup

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CONFIGWRITE A-3 (W-1; seam chat <-> config provider): on a real room whose
// settings.json holds a retired key, deleting a channel that has an
// instruction and messages answers 200, the purge finishes with no
// "purge failed" line, the channel's instruction file is gone, and the
// retired-key warning is still on the server log.
// A-4 (W-1; journey): the same room accepts a change of normal_delay_ms through
// the settings route the page uses, the value applies, and the retired-key
// problem is still listed in GET /v1/config.
func TestConfigwriteA3A4RetiredKeyDoesNotBlockWrites(t *testing.T) {
	f := newFixture(t)
	f.up()
	op := f.sender()
	serverLog := func() string {
		raw, _ := os.ReadFile(filepath.Join(f.teamup(), "logs", "server.log"))
		return string(raw)
	}

	// A channel with an instruction and messages, made on a clean folder; then the
	// retired key arrives in settings.json and the room restarts.
	member := f.p4Actor("cw-reader")
	ch := f.p4Channel(op, "cw-doomed")
	ins := "/v1/channels/" + ch + "/instructions"
	if r := f.p4JSON(http.MethodPut, ins, op, map[string]any{"expected_revision": 0, "text": "CONFIGWRITE scratch instruction"}); r.status >= 300 {
		t.Fatalf("fixture precondition: channel instruction write answered %d %s", r.status, r.body)
	}
	for i := 0; i < 5; i++ {
		f.p4Send(op, ch, []string{member.id}, "cw message", "normal")
	}
	file := filepath.Join(f.teamup(), "config", "instructions", "channels", ch+".md")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("fixture precondition: the channel's instruction file is not on disk: %v", err)
	}
	f.down()
	f.writeCfg("settings.json", settingsJSON("land_message_bytes", "16384", "normal_delay_ms", "60000"))
	f.up()
	op = f.sender()
	if !strings.Contains(serverLog(), "land_message_bytes: was removed") {
		t.Fatalf("fixture precondition: the room did not warn about the retired key at start\n%s", serverLog())
	}

	// A-3
	var doc struct {
		Revision int64 `json:"revision"`
	}
	got := f.p4JSON(http.MethodGet, "/v1/channels/"+ch, op, nil)
	if err := json.Unmarshal(got.body, &doc); err != nil || doc.Revision < 1 {
		t.Fatalf("fixture precondition: channel revision: %s", got.body)
	}
	del := f.p4JSON(http.MethodPost, "/v1/channels/"+ch+":delete", op, map[string]any{"expected_revision": doc.Revision})
	if del.status != http.StatusOK {
		t.Fatalf("CONFIGWRITE_PRODUCT_FAILURE: deleting a channel with a retired key in settings.json answered %d %s, want 200\n%s", del.status, del.body, serverLog())
	}
	f.waitFor(30*time.Second, func() bool {
		return strings.Contains(serverLog(), "Deleting channel "+ch+": done") || strings.Contains(serverLog(), "purge failed")
	}, "the purge to end")
	if strings.Contains(serverLog(), "purge failed") {
		t.Fatalf("CONFIGWRITE_PRODUCT_FAILURE: the purge failed:\n%s", serverLog())
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the deleted channel's instruction file is still there (stat err %v)", err)
	}
	if r := f.p4JSON(http.MethodGet, "/v1/channels/"+ch, op, nil); r.status != http.StatusNotFound {
		t.Errorf("the deleted channel answered %d, want 404", r.status)
	}
	if !strings.Contains(serverLog(), "land_message_bytes: was removed") {
		t.Errorf("the retired-key warning is no longer on the server log")
	}

	// A-4
	var cfg struct {
		Revision string `json:"revision"`
		Problems []any  `json:"problems"`
	}
	f.do(http.MethodGet, "/v1/config", op, nil).decode(t, &cfg)
	if len(cfg.Problems) == 0 {
		t.Fatalf("fixture precondition: GET /v1/config lists no problem for the retired key")
	}
	r := f.do(http.MethodPut, "/v1/config/settings", op, map[string]any{"expected_revision": cfg.Revision, "values": map[string]any{"normal_delay_ms": 45000}})
	if r.Status != http.StatusOK {
		t.Fatalf("CONFIGWRITE_PRODUCT_FAILURE: saving normal_delay_ms with a retired key in settings.json answered %d %s, want 200", r.Status, r.Body)
	}
	if !strings.Contains(f.readCfg("settings.json"), "45000") {
		t.Errorf("the saved value is not in settings.json:\n%s", f.readCfg("settings.json"))
	}
	var after struct {
		Problems []any `json:"problems"`
	}
	f.do(http.MethodGet, "/v1/config", op, nil).decode(t, &after)
	if len(after.Problems) == 0 {
		t.Errorf("the retired-key problem disappeared from GET /v1/config after the save")
	}
}
