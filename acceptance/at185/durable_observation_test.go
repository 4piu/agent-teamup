//go:build acceptance

package at185

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type durableTable struct {
	Schema []map[string]any `json:"schema"`
	Rows   []map[string]any `json:"rows"`
}
type durableObservation map[string]durableTable

// This reads only the tester's scratch database, in one read transaction.
// Actual table/column presence is checked at runtime. It never opens a live DB,
// migrates, writes SQL, or pretends that memory-only delivery state is durable.
func (r *room) observeDurable(name string) durableObservation {
	r.t.Helper()
	r.retainEvidence = true
	path := filepath.Join(r.path, ".teamup", "data", "room.sqlite3")
	rel, err := filepath.Rel(r.root, path)
	if err != nil || rel == ".." || filepath.IsAbs(rel) {
		r.t.Fatal("FIXTURE: database is outside owned scratch root")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		r.t.Fatalf("FIXTURE: scratch room database absent: %v", err)
	}
	const script = `import json, pathlib, sqlite3, sys
path=pathlib.Path(sys.argv[1]).resolve()
db=sqlite3.connect(path.as_uri()+"?mode=ro", uri=True, timeout=1)
db.row_factory=sqlite3.Row
db.execute("PRAGMA query_only=ON")
db.execute("BEGIN")
required={
 "mailbox_entries":["message_id","recipient_member_id","state","acknowledged_at_us","acknowledged_by_session_id","seen_at_us","wake_covered_at_us"],
 "mailbox_notices":["notice_id"],
 "wake_correlations":["wake_id","received_at_us"],
 "wake_health":["member_id"],
 "wake_report_replays":["report_id"]}
out={}
for table,fields in required.items():
 schema=[dict(row) for row in db.execute('PRAGMA table_info("'+table+'")')]
 columns={row["name"] for row in schema}
 missing=set(fields)-columns
 if missing: raise RuntimeError("scratch schema missing "+table+":"+str(sorted(missing)))
 rows=[{key:({"sqlite_blob_hex":value.hex()} if isinstance(value,bytes) else value) for key,value in dict(row).items()} for row in db.execute('SELECT * FROM "'+table+'"')]
 rows.sort(key=lambda row:json.dumps(row,sort_keys=True))
 out[table]={"schema":schema,"rows":rows}
db.rollback()
db.close()
print(json.dumps(out,sort_keys=True))
`
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "python3", "-c", script, path).CombinedOutput()
	if err != nil {
		r.t.Fatalf("FIXTURE: read-only durable observation failed: %v\n%s", err, data)
	}
	var observation durableObservation
	decode(r.t, string(data), &observation)
	if err := os.WriteFile(filepath.Join(r.root, "durable-"+name+".json"), data, 0600); err != nil {
		r.t.Fatal(err)
	}
	return observation
}

func (s durableObservation) mail(t *testing.T, id, recipient string) map[string]any {
	t.Helper()
	for _, row := range s["mailbox_entries"].Rows {
		if row["message_id"] == id && row["recipient_member_id"] == recipient {
			return row
		}
	}
	t.Fatalf("FIXTURE: durable mail row not found: %s recipient %s", id, recipient)
	return nil
}

func TestPreparationBetweenReadAndHandoverLeavesMailLedgerUnchanged(t *testing.T) {
	r := newRoom(t)
	p := r.faultProxy()
	h := r.join("18500018-0000-4000-8000-000000000018", true)
	inbox := p.hold("*/inbox", false)
	defer inbox.open()
	const body = "AT185_DURABLE complete task remains explicitly actionable"
	id := r.send(h.member, body, "urgent")
	containsAll(t, awaitGate(t, inbox), id, body)
	before := r.observeDurable("inbox-response-held")
	rowBefore := before.mail(t, id, h.member)
	if rowBefore["state"] != "unread" || rowBefore["seen_at_us"] != nil || rowBefore["acknowledged_at_us"] != nil || rowBefore["acknowledged_by_session_id"] != nil {
		t.Fatalf("preparation read changed seen/ack ledger: %+v", rowBefore)
	}
	fence := p.hold("/v1/members/"+h.member+"/delivery-fence", false)
	defer fence.open()
	inbox.open()
	var served map[string]any
	decode(t, awaitGate(t, fence), &served)
	if _, ok := served["fence"].(map[string]any); !ok {
		t.Fatal("FIXTURE: held successful response is not a delivery fence")
	}
	after := r.observeDurable("final-fence-response-held")
	rowAfter := after.mail(t, id, h.member)
	for _, field := range []string{"state", "acknowledged_at_us", "acknowledged_by_session_id", "seen_at_us", "wake_covered_at_us"} {
		if !reflect.DeepEqual(rowBefore[field], rowAfter[field]) {
			t.Fatalf("preparation changed durable mail %s: before=%v after=%v", field, rowBefore[field], rowAfter[field])
		}
	}
	// Full correlation/health/replay tables are retained as observations. Their
	// outer delivery lifecycle may legitimately move; SQL cannot prove purity
	// of connector presentation, lease timers or in-memory coalescing.
	h.quiet()
	fence.open()
	containsAll(t, h.wake(), id, body)
	stillUnread(t, r, h, id)
	r.observeDurable("native-delivered")
	h.ack(id)
	ack := r.observeDurable("explicitly-acknowledged").mail(t, id, h.member)
	if ack["state"] != "acknowledged" || ack["acknowledged_at_us"] == nil || ack["acknowledged_by_session_id"] == nil {
		t.Fatalf("explicit acknowledgement absent from durable ledger: %+v", ack)
	}
}
