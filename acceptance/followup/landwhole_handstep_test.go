//go:build acceptance && p4a2seam

package followup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	_ "modernc.org/sqlite"
)

// handStepRemoveKeys deletes both byte settings from settings.json and every
// members/<id>.json, keeping every other key and the file's format_version.
func handStepRemoveKeys(t *testing.T, f *fixture) {
	t.Helper()
	files := []string{f.cfgPath("settings.json")}
	more, _ := filepath.Glob(f.cfgPath("members/*.json"))
	files = append(files, more...)
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("hand step: %s: %v", file, err)
		}
		delete(doc, "land_message_bytes")
		delete(doc, "land_batch_bytes")
		out, _ := json.MarshalIndent(doc, "", "  ")
		if err := os.WriteFile(file, append(out, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// handStepSQL is the L-8 record step, as SQL on the stopped room's database
// (the body column is a BLOB, so the JSON functions read it as text): every stored client record whose batch is not null loses mb and bb,
// gets shown replaced by its IDs in order, and its revision goes up by one.
const handStepSQL = `
UPDATE client_records SET
  body = CAST(json_set(
    json_remove(CAST(body AS TEXT), '$.batch.mb', '$.batch.bb'),
    '$.batch.shown',
    json((SELECT json_group_array(id) FROM (SELECT json_extract(value, '$.id') AS id FROM json_each(json_extract(CAST(body AS TEXT), '$.batch.shown')) ORDER BY key)))
  ) AS BLOB),
  revision = revision + 1
WHERE json_type(CAST(body AS TEXT), '$.batch') = 'object'`

func openRoomDB(t *testing.T, f *fixture) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(f.teamup(), "data", "room.sqlite3")}).String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func enrollMember(t *testing.T, f *fixture, subject string) (localroom.Options, string) {
	t.Helper()
	options := localroom.Options{
		ProjectRoot: f.project, Subject: subject,
		Profile: connectorchat.Profile{AdapterID: "teamup.fixture", AdapterVersion: "1", SubjectNamespace: "fixture", DisplayPrefix: "LW", Description: "LANDWHOLE hand step"},
	}
	joined, err := localroom.Enroll(context.Background(), options, "lw-join-"+subject)
	if err != nil || joined.Outcome != localroom.JoinEnrolled {
		t.Fatalf("fixture precondition: join: %v (outcome %q)", err, joined.Outcome)
	}
	return options, joined.MemberID
}

func messageSequence(t *testing.T, f *fixture, id string) int64 {
	t.Helper()
	var m struct {
		Sequence int64 `json:"accepted_sequence"`
	}
	f.do("GET", "/v1/messages/"+id, f.operator(), nil).decode(t, &m)
	return m.Sequence
}

// LANDWHOLE A-6 (L-6, L-8), the rehearsal on a scratch room copy: a room with
// the two keys in settings.json and a member file, and one client record with a
// batch in flight in the retired shape (mb, bb, shown as {id, cut}) next to one
// with no batch. The L-8 hand step runs on the stopped room; the candidate
// then starts with no problem line, the in-flight batch is looked up and, being
// uncertain, lands again whole from the new IDs-only record, and the record
// with no batch is untouched. The live-room snapshot arm is run only when the
// delivery PM gives that slot.
func TestLandwholeA6HandStep(t *testing.T) {
	f := newFixture(t)
	f.up()
	optionsA, memberA := enrollMember(t, f, "123e4567-e89b-12d3-a456-4266141740a1")
	_, memberB := enrollMember(t, f, "123e4567-e89b-12d3-a456-4266141740a2")
	person, channel := f.sender(), f.channelID(f.operator())
	bodies := []string{"lw-h1-" + strings.Repeat("h", 6000), "lw-h2-" + strings.Repeat("i", 9000)}
	var ids []string
	for _, body := range bodies {
		ids = append(ids, f.post(person, channel, memberA, body, nil).ID)
	}
	first, last := messageSequence(t, f, ids[0]), messageSequence(t, f, ids[1])
	f.down()
	f.writeCfg("settings.json", fileWith(2, "normal_delay_ms", "1000", "land_message_bytes", "4096", "land_batch_bytes", "49152"))
	f.writeCfg("members/"+memberA+".json", memberJSON("land_message_bytes", "8192", "land_batch_bytes", "65536", "normal_delay_ms", "2000"))

	oldBatch := fmt.Sprintf(`{"delivered_through":%d,"instructions_through":0,"batch":{"id":"bat_0000000000000000000000000a","attempt":1,"through":%d,"instructions_through":0,"shown":[{"id":%q,"cut":false},{"id":%q,"cut":true}],"k":0,"v":0,"mb":4096,"bb":49152},"seen_pending":[],"read_ahead":[]}`, first-1, last, ids[0], ids[1])
	noBatch := `{"delivered_through":0,"instructions_through":0,"batch":null,"seen_pending":[],"read_ahead":[]}`
	db := openRoomDB(t, f)
	for _, row := range []struct {
		member, body string
		revision     int
	}{{memberA, oldBatch, 3}, {memberB, noBatch, 5}} {
		if _, err := db.Exec(`INSERT INTO client_records(member_id,revision,body) VALUES(?,?,?) ON CONFLICT(member_id) DO UPDATE SET revision=excluded.revision, body=excluded.body`, row.member, row.revision, []byte(row.body)); err != nil {
			t.Fatalf("fixture precondition: record: %v", err)
		}
	}

	// The hand step.
	handStepRemoveKeys(t, f)
	if _, err := db.Exec(handStepSQL); err != nil {
		t.Fatalf("hand step: %v", err)
	}
	var revA, revB int
	var bodyA, bodyB string
	_ = db.QueryRow(`SELECT revision, body FROM client_records WHERE member_id=?`, memberA).Scan(&revA, &bodyA)
	_ = db.QueryRow(`SELECT revision, body FROM client_records WHERE member_id=?`, memberB).Scan(&revB, &bodyB)
	_ = db.Close()
	if revA != 4 || strings.Contains(bodyA, `"mb"`) || strings.Contains(bodyA, `"bb"`) || strings.Contains(bodyA, `"cut"`) || !strings.Contains(bodyA, `"shown":["`+ids[0]+`","`+ids[1]+`"]`) {
		t.Fatalf("hand step result for the in-flight record: revision %d body %s", revA, bodyA)
	}
	if revB != 5 || bodyB != noBatch {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the record with no batch is untouched: revision %d body %s", revB, bodyB)
	}
	memberFiles, _ := filepath.Glob(f.cfgPath("members/*.json"))
	for _, file := range append([]string{f.cfgPath("settings.json")}, memberFiles...) {
		if raw, _ := os.ReadFile(file); bytes.Contains(raw, []byte("land_message_bytes")) || bytes.Contains(raw, []byte("land_batch_bytes")) {
			t.Fatalf("hand step left a key in %s", file)
		}
	}

	// Start the candidate on the stepped room.
	f.up()
	if f.socket() == "" {
		t.Fatal("LANDWHOLE_PRODUCT_FAILURE: the room did not start on the stepped state")
	}
	shown, errOut, _ := f.run("config", "show")
	logs := readLogs(filepath.Join(f.teamup(), "logs"))
	if all := shown + errOut + logs; strings.Contains(all, "land_message_bytes") || strings.Contains(all, "land_batch_bytes") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a problem line still names a removed key:\n%.600s", all)
	}
	room, err := localroom.New(context.Background(), optionsA)
	if err != nil {
		t.Fatalf("LANDWHOLE_PRODUCT_FAILURE: the connector cannot attach on the stepped room: %v", err)
	}
	t.Cleanup(func() { _ = room.Close(context.Background()) })
	app := newStandIn()
	if err := room.StartDelivery(app); err != nil {
		t.Fatalf("LANDWHOLE_PRODUCT_FAILURE: StartDelivery on the stepped record: %v", err)
	}
	// The in-flight batch is looked up (uncertain), then lands again whole.
	f.waitFor(150*time.Second, func() bool { return app.count() >= 1 }, "LANDWHOLE_PRODUCT_FAILURE: the in-flight batch is handled and lands again")
	got := app.text(0)
	for i, body := range bodies {
		if !strings.Contains(got, body) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d lands whole in the replay (%d bytes landed)", i, len(got))
		}
	}
	if strings.Contains(got, "bat_0000000000000000000000000a") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the replay carries a new batch ID (ReplayNewID)")
	}
	if strings.Contains(got, "Read the rest with the message tool") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: no pointer line in the replay")
	}
}
