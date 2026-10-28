//go:build acceptance

package followup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// FUC-1 (S3): a member's own delivery settings (F1, A5, A19 to A22). Stage:
// slice. The observables are the room's files, CLI, bootstrap answers and event
// streams; no connector or page code runs. Assumptions awaiting a ruling
// (Q1 to Q3 sent to Claude-PM) are kept in one place each: memberFileFormat,
// memberEventRevisions.

// memberFileFormat is the format_version a member override file carries.
const memberFileFormat = 2

func settingsJSON(pairs ...string) string { return fileWith(2, pairs...) }
func memberJSON(pairs ...string) string   { return fileWith(memberFileFormat, pairs...) }

func fileWith(format int, pairs ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{\n  \"format_version\": %d", format)
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, ",\n  %q: %s", pairs[i], pairs[i+1])
	}
	b.WriteString("\n}\n")
	return b.String()
}

func (f *fixture) cfgPath(rel string) string {
	return filepath.Join(f.teamup(), "config", filepath.FromSlash(rel))
}

func (f *fixture) writeCfg(rel, content string) {
	f.t.Helper()
	path := f.cfgPath(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) rmCfg(rel string) {
	f.t.Helper()
	if err := os.Remove(f.cfgPath(rel)); err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
}

func (f *fixture) readCfg(rel string) string {
	data, err := os.ReadFile(f.cfgPath(rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(data)
}

func (f *fixture) reload() (string, int) {
	f.t.Helper()
	out, errOut, code := f.run("config", "reload")
	return out + errOut, code
}

var folderRevision = regexp.MustCompile(`Configuration ([0-9a-f]{12})\.`)

// shownRevision is the folder revision `teamup config show` states.
func (f *fixture) shownRevision() string {
	f.t.Helper()
	out, errOut, _ := f.run("config", "show")
	m := folderRevision.FindStringSubmatch(out + errOut)
	if m == nil {
		f.t.Fatalf("`teamup config show` states no folder revision:\n%s%s", out, errOut)
	}
	return m[1]
}

type s3Member struct {
	subject, name, id, handle string
	ledger                    *ledger
}

type bootSettings struct {
	Revision string
	Normal   int64
	Low      int64
}

// bootstrapOf connects the member afresh and returns the settings its
// bootstrap carries. Connecting again replaces the member's earlier connection.
func (f *fixture) bootstrapOf(m *s3Member) bootSettings {
	f.t.Helper()
	c := f.connect(m.subject, m.name, nil)
	if c.Handle == "" {
		f.t.Fatalf("fixture precondition: %s cannot connect: %d %s", m.name, c.Result.Status, c.Result.Body)
	}
	m.handle = c.Handle
	var body struct {
		Settings struct {
			Revision string `json:"revision"`
			Values   struct {
				Normal int64 `json:"normal_delay_ms"`
				Low    int64 `json:"low_delay_ms"`
			} `json:"values"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(c.Result.Body, &body); err != nil || body.Settings.Revision == "" {
		f.t.Fatalf("the agent bootstrap carries no settings snapshot: %v\n%.600s", err, c.Result.Body)
	}
	return bootSettings{body.Settings.Revision, body.Settings.Values.Normal, body.Settings.Values.Low}
}

// configAs reads GET /v1/config as the caller (A28): an agent session gets its
// effective revision and values, operator and service sessions the folder's.
func (f *fixture) configAs(handle string) (revision string, normal int64) {
	f.t.Helper()
	r := f.do(http.MethodGet, "/v1/config", handle, nil)
	var doc struct {
		Revision string `json:"revision"`
		Entries  []struct {
			Key     string `json:"key"`
			Running any    `json:"running"`
		} `json:"entries"`
	}
	if r.Status != http.StatusOK {
		f.t.Fatalf("GET /v1/config: %d %s", r.Status, r.Body)
	}
	r.decode(f.t, &doc)
	for _, e := range doc.Entries {
		if e.Key == "normal_delay_ms" {
			if v, ok := e.Running.(float64); ok {
				normal = int64(v)
			}
		}
	}
	return doc.Revision, normal
}

// watch opens (or reopens) the member's event stream from now.
func (f *fixture) watch(m *s3Member) {
	f.t.Helper()
	m.ledger = f.openLedger(m.handle, f.through(m.handle))
}

var eventRevision = regexp.MustCompile(`"revision"\s*:\s*"([0-9a-f]+)"`)

// memberEventRevisions: the revision of each config.changed durable event the
// stream has delivered (A21 Q3: the member's effective revision for a
// member-targeted event, the folder revision for a room-wide one).
func memberEventRevisions(l *ledger) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, fr := range l.frames {
		if fr.Event == "durable.event" && strings.Contains(fr.Data, `"config.changed"`) {
			if m := eventRevision.FindStringSubmatch(fr.Data); m != nil {
				out = append(out, m[1])
			} else {
				out = append(out, "?")
			}
		}
	}
	return out
}

func (f *fixture) expectEvents(l *ledger, who string, want int, window time.Duration) []string {
	f.t.Helper()
	if want > 0 {
		f.waitFor(window, func() bool { return len(memberEventRevisions(l)) >= want }, fmt.Sprintf("%d config.changed on %s's stream", want, who))
	}
	time.Sleep(1500 * time.Millisecond) // a longer wait proves none extra arrives
	got := memberEventRevisions(l)
	if len(got) != want {
		f.t.Errorf("%s's stream received %d config.changed (%v), want %d", who, len(got), got, want)
	}
	return got
}

type s3Room struct {
	f       *fixture
	op      string
	a, b, c *s3Member
	opLed   *ledger
}

func newS3Room(t *testing.T) *s3Room {
	f := newFixture(t)
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000"))
	f.up()
	r := &s3Room{f: f, op: f.operator()}
	for i, m := range []**s3Member{&r.a, &r.b, &r.c} {
		letter := string(rune('a' + i))
		*m = &s3Member{subject: "s3-" + letter, name: "S3 " + strings.ToUpper(letter)}
		(*m).id = f.enroll((*m).subject, (*m).name)
		f.bootstrapOf(*m)
	}
	return r
}

func (r *s3Room) list() []*s3Member {
	var out []*s3Member
	for _, m := range []*s3Member{r.a, r.b, r.c} {
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// watchAll reopens every stream (a fresh bootstrap replaces a connection, so
// streams are opened after the bootstraps they belong to).
func (r *s3Room) watchAll() {
	for _, m := range r.list() {
		r.f.bootstrapOf(m)
		r.f.watch(m)
	}
	r.opLed = r.f.openLedger(r.op, r.f.through(r.op))
}

const defaultNormal = 1000

// FUC-1a, 1b: an override reaches only its member, again when it changes.
func TestFUC1aOverrideReachesOnlyItsMember(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	baseB := f.bootstrapOf(r.b)
	r.watchAll()
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	out, code := f.reload()
	if code != 0 || !strings.Contains(out, "Applied configuration") {
		t.Fatalf("reload: exit %d\n%s", code, out)
	}
	aEvents := r.f.expectEvents(r.a.ledger, "A", 1, 10*time.Second)
	f.expectEvents(r.b.ledger, "B", 0, 0)
	f.expectEvents(r.opLed, "the operator", 0, 0)
	// A28: after the hint, GET /v1/config as A shows A's new value and effective
	// revision, and as B shows B's unchanged ones.
	aRev, aCfg := f.configAs(r.a.handle)
	bRev, bCfg := f.configAs(r.b.handle)
	if aCfg != 2000 || bCfg != defaultNormal || bRev != baseB.Revision || aRev == baseB.Revision {
		t.Errorf("GET /v1/config: A reads %d at %s, B reads %d at %s; want A=2000 at a new effective revision, B=%d at %s", aCfg, aRev, bCfg, bRev, defaultNormal, baseB.Revision)
	}
	a := f.bootstrapOf(r.a)
	b := f.bootstrapOf(r.b)
	if a.Revision != aRev || b.Revision != bRev {
		t.Errorf("a fresh bootstrap (A %s, B %s) disagrees with GET /v1/config (A %s, B %s)", a.Revision, b.Revision, aRev, bRev)
	}
	if a.Normal != 2000 || b.Normal != defaultNormal || b.Revision != baseB.Revision {
		t.Fatalf("A reads %+v, B reads %+v (before: %+v); want A=2000, B unchanged at %d", a, b, baseB, defaultNormal)
	}
	_ = aEvents
	shown, errOut, _ := f.run("config", "show")
	if !strings.Contains(shown+errOut, r.a.id) || !strings.Contains(shown+errOut, "2000") {
		t.Errorf("`config show` does not list A's override as its own fact:\n%s%s", shown, errOut)
	}

	// FUC-1b: change it; again only A.
	r.watchAll()
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "3000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("second reload: %d\n%s", code, out)
	}
	f.expectEvents(r.a.ledger, "A", 1, 10*time.Second)
	f.expectEvents(r.b.ledger, "B", 0, 0)
	f.expectEvents(r.opLed, "the operator", 0, 0)
	if _, v := f.configAs(r.a.handle); v != 3000 {
		t.Fatalf("GET /v1/config as A reads %d after the change, want 3000", v)
	}
	if got := f.bootstrapOf(r.a); got.Normal != 3000 {
		t.Fatalf("A reads %d after the change, want 3000", got.Normal)
	}
}

// FUC-1c, 1d: the room default moves and A keeps its override; removing the
// override returns A to the default.
func TestFUC1cdDefaultMovesAndOverrideRemoved(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	r.watchAll()
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1500"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	f.expectEvents(r.opLed, "the operator", 1, 10*time.Second)
	if rev, _ := f.configAs(r.op); rev != f.shownRevision() {
		t.Errorf("GET /v1/config as the operator answers revision %s, the folder revision is %s (A28)", rev, f.shownRevision())
	}
	if _, v := f.configAs(r.b.handle); v != 1500 {
		t.Errorf("GET /v1/config as B reads %d after the default moved, want 1500", v)
	}
	if _, v := f.configAs(r.a.handle); v != 2000 {
		t.Errorf("GET /v1/config as A reads %d, want its override 2000", v)
	}
	if a, b := f.bootstrapOf(r.a), f.bootstrapOf(r.b); a.Normal != 2000 || b.Normal != 1500 {
		t.Fatalf("after the default moved A reads %d (want its override 2000), B reads %d (want 1500)", a.Normal, b.Normal)
	}
	// 1d: remove A's file.
	r.watchAll()
	f.rmCfg("members/" + r.a.id + ".json")
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload after removing the override: %d\n%s", code, out)
	}
	f.expectEvents(r.a.ledger, "A", 1, 10*time.Second)
	f.expectEvents(r.b.ledger, "B", 0, 0)
	if got := f.bootstrapOf(r.a); got.Normal != 1500 {
		t.Fatalf("A reads %d after its override was removed, want the default 1500", got.Normal)
	}
	if out, _ := f.reload(); !strings.Contains(out, "No changes.") {
		t.Fatalf("a second reload must print `No changes.`:\n%s", out)
	}
}

// defect is one way a member override can be wrong.
type defect struct {
	name, content string
	key           string // named in the problem line when the defect is a key problem
	unreadable    bool
}

var s3Defects = []defect{
	{name: "unparseable", content: "{ not json"},
	{name: "wrong type", content: memberJSON("normal_delay_ms", `"2000"`), key: "normal_delay_ms"},
	{name: "out of range", content: memberJSON("normal_delay_ms", "-5"), key: "normal_delay_ms"},
	{name: "not a delivery key", content: memberJSON("excerpt_bytes", "300"), key: "excerpt_bytes"},
	{name: "retired key", content: memberJSON("agents_after_server_restart", `"restart"`), key: "agents_after_server_restart"},
	{name: "missing format_version", content: "{\n  \"normal_delay_ms\": 2000\n}\n", key: "format_version"},
	{name: "wrong format_version", content: fileWith(1, "normal_delay_ms", "2000"), key: "format_version"},
	{name: "empty file", content: ""},
	{name: "unreadable", content: memberJSON("normal_delay_ms", "2000"), unreadable: true},
}

// FUC-1e: an invalid override applies nothing, wherever it sits among valid edits.
func TestFUC1eInvalidOverrideAppliesNothing(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	ids := []string{r.a.id, r.b.id, r.c.id}
	sort.Strings(ids)
	members := map[string]*s3Member{r.a.id: r.a, r.b.id: r.b, r.c.id: r.c}
	baseline := f.bootstrapOf(r.a)
	shownBefore, _, _ := f.run("config", "show")
	for _, d := range s3Defects {
		for pos, badID := range []string{ids[0], ids[1], ids[2]} {
			label := fmt.Sprintf("%s at position %d", d.name, pos+1)
			writtenFiles := map[string]string{}
			// valid edits: the room default and the other two members' overrides
			f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1700"))
			writtenFiles["settings.json"] = f.readCfg("settings.json")
			for _, id := range ids {
				rel := "members/" + id + ".json"
				if id == badID {
					f.writeCfg(rel, d.content)
					if d.unreadable {
						_ = os.Chmod(f.cfgPath(rel), 0o000)
					}
				} else {
					f.writeCfg(rel, memberJSON("normal_delay_ms", "2500"))
				}
				if !d.unreadable || id != badID {
					writtenFiles[rel] = f.readCfg(rel)
				}
			}
			r.watchAll()
			out, code := f.reload()
			if code == 0 || !strings.Contains(out, "Nothing applied.") {
				t.Errorf("%s: want a non-zero exit and `Nothing applied.`, got exit %d:\n%s", label, code, out)
			}
			prefix := "members/" + badID + ".json: "
			var line string
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(l), prefix) {
					line = strings.TrimSpace(l)
				}
			}
			if line == "" || (d.key != "" && !strings.Contains(line, d.key)) {
				t.Errorf("%s: no problem line `%s…` naming %q in:\n%s", label, prefix, d.key, out)
			}
			if shown, _, _ := f.run("config", "show"); shown != shownBefore {
				t.Errorf("%s: `config show` changed after a refused reload", label)
			}
			for rel, want := range writtenFiles {
				if got := f.readCfg(rel); got != want {
					t.Errorf("%s: the room rewrote %s", label, rel)
				}
			}
			for _, m := range members {
				f.expectEvents(m.ledger, m.name, 0, 0)
			}
			f.expectEvents(r.opLed, "the operator", 0, 0)
			if got := f.bootstrapOf(r.a); got != baseline {
				t.Errorf("%s: A's bootstrap reads %+v, was %+v", label, got, baseline)
			}
			// restore a clean folder for the next round
			for _, id := range ids {
				_ = os.Chmod(f.cfgPath("members/"+id+".json"), 0o600)
				f.rmCfg("members/" + id + ".json")
			}
			f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1000"))
			if out, code := f.reload(); code != 0 {
				t.Fatalf("%s: restoring the folder failed: %d\n%s", label, code, out)
			}
		}
	}
}

// FUC-1f: a hand edit of an override blocks a write until reload, then both kept.
func TestFUC1fHandEditBlocksWriteUntilReload(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	var doc struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", r.op, nil).decode(t, &doc)
	write := f.do(http.MethodPut, "/v1/config/settings", r.op, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"excerpt_bytes": 321}})
	if write.Status != http.StatusConflict || write.errorCode() != "config_edited" {
		t.Fatalf("a write over an unreloaded hand edit must be refused with 409 config_edited, got %d %s", write.Status, write.Body)
	}
	if !strings.Contains(f.readCfg("members/"+r.a.id+".json"), "2000") {
		t.Fatal("the hand edit was changed by the refused write")
	}
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	f.do(http.MethodGet, "/v1/config", r.op, nil).decode(t, &doc)
	if w := f.do(http.MethodPut, "/v1/config/settings", r.op, map[string]any{"expected_revision": doc.Revision, "values": map[string]any{"excerpt_bytes": 321}}); w.Status != http.StatusOK {
		t.Fatalf("after reload the write must succeed, got %d %s", w.Status, w.Body)
	}
	if a := f.bootstrapOf(r.a); a.Normal != 2000 {
		t.Fatalf("A reads %d, want its override 2000 kept alongside the write", a.Normal)
	}
	if !strings.Contains(f.readCfg("settings.json"), "321") {
		t.Fatal("the written setting is missing from settings.json")
	}
}

// FUC-1g: overrides survive a restart.
func TestFUC1gOverridePersistsAcrossRestart(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	f.down()
	f.up()
	if a, b := f.bootstrapOf(r.a), f.bootstrapOf(r.b); a.Normal != 2000 || b.Normal != defaultNormal {
		t.Fatalf("after restart A reads %d (want 2000) and B reads %d (want %d)", a.Normal, b.Normal, defaultNormal)
	}
}

func (f *fixture) dismiss(op, id string) {
	f.t.Helper()
	out, errOut, code := f.run("chat", "dismiss", id, "--yes")
	if code != 0 {
		f.t.Fatalf("fixture precondition: dismiss %s: exit %d\n%s%s", id, code, out, errOut)
	}
}

// FUC-1h: removing a member deletes its override and a new member inherits none.
func TestFUC1hRemovalDeletesTheOverride(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	f.dismiss(r.op, r.a.id)
	f.waitFor(10*time.Second, func() bool { _, err := os.Stat(f.cfgPath("members/" + r.a.id + ".json")); return os.IsNotExist(err) }, "A's override file to be deleted")
	out, code := f.reload()
	if code != 0 || strings.Contains(out, r.a.id) {
		t.Fatalf("a later reload must succeed and not mention the removed member: exit %d\n%s", code, out)
	}
	n := &s3Member{subject: "s3-new", name: "S3 New"}
	n.id = f.enroll(n.subject, n.name)
	if got := f.bootstrapOf(n); got.Normal != defaultNormal {
		t.Fatalf("a new member reads %d, want the default %d (no inherited override)", got.Normal, defaultNormal)
	}
}

// FUC-1i: one reload, one event per affected client, carrying only its own revision.
func TestFUC1iOneReloadOneEventPerClient(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	r.watchAll()
	f.writeCfg("settings.json", settingsJSON("normal_delay_ms", "1300"))
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	f.writeCfg("members/"+r.b.id+".json", memberJSON("low_delay_ms", "9000"))
	if out, code := f.reload(); code != 0 {
		t.Fatalf("reload: %d\n%s", code, out)
	}
	// A27 Q3: a room-wide change that also changes a member's effective values
	// sends both events. A and B each get their own member event plus the
	// room-wide one; C, with no override, gets the room-wide event only.
	for _, m := range []*s3Member{r.a, r.b, r.c} {
		f.waitFor(10*time.Second, func() bool { return len(memberEventRevisions(m.ledger)) >= 1 }, m.name+"'s events")
	}
	time.Sleep(1500 * time.Millisecond)
	aRev, aNormal := f.configAs(r.a.handle)
	bRev, _ := f.configAs(r.b.handle)
	a, b := f.bootstrapOf(r.a), f.bootstrapOf(r.b)
	if aRev != a.Revision || bRev != b.Revision || aNormal != 2000 || a.Revision == b.Revision {
		t.Errorf("GET /v1/config (A %s=%d, B %s) must agree with the fresh bootstrap (A %s=%d, B %s) and differ between A and B", aRev, aNormal, bRev, a.Revision, a.Normal, b.Revision)
	}
	for m, want := range map[*s3Member]int{r.a: 2, r.b: 2, r.c: 1} {
		if got := memberEventRevisions(m.ledger); len(got) != want {
			t.Errorf("%s received %d config.changed (%v), want %d", m.name, len(got), got, want)
		}
	}
	if got := memberEventRevisions(r.opLed); len(got) != 1 {
		t.Errorf("the operator must receive exactly one config.changed, got %v", got)
	}
	// A28: each member's GET /v1/config agrees with its fresh bootstrap, the
	// operator's with the folder revision.
	if rev, _ := f.configAs(r.op); rev != f.shownRevision() {
		t.Errorf("GET /v1/config as the operator answers %s, the folder revision is %s", rev, f.shownRevision())
	}
}

// FUC-1k (A21 Q4): a file left for a dismissed member is repaired, not refused.
func TestFUC1kDismissedMembersFileIsRepaired(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	f.dismiss(r.op, r.a.id)
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	out, code := f.reload()
	if code != 0 {
		t.Fatalf("a leftover file of a dismissed member must be repaired at reload, got exit %d:\n%s", code, out)
	}
	if _, err := os.Stat(f.cfgPath("members/" + r.a.id + ".json")); err == nil {
		t.Fatal("the dismissed member's file is still there after reload")
	}
	line := "members/" + r.a.id + ".json: removed (member was removed)."
	shown, errOut, _ := f.run("config", "show")
	if !strings.Contains(out+shown+errOut+readLogs(filepath.Join(f.teamup(), "logs")), line) {
		t.Errorf("no diagnostic line %q in the reload output, `config show` or the logs", line)
	}
	// and at start
	f.writeCfg("members/"+r.a.id+".json", memberJSON("normal_delay_ms", "2000"))
	f.down()
	f.up()
	if f.socket() == "" {
		t.Fatal("the room did not start with a leftover file for a dismissed member")
	}
	if _, err := os.Stat(f.cfgPath("members/" + r.a.id + ".json")); err == nil {
		t.Fatal("the leftover file survived the start")
	}
}

// FUC-1l (A6 item 5, A21 Q4): a file for an ID that never was a member refuses
// the reload and, at start, is left out with the line shown.
func TestFUC1lUnknownMemberFile(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	const ghost = "mem_0000000000000000000000000z"
	f.writeCfg("members/"+ghost+".json", memberJSON("normal_delay_ms", "2000"))
	out, code := f.reload()
	if code == 0 || !strings.Contains(out, "Nothing applied.") || !strings.Contains(out, "members/"+ghost+".json: not a member") {
		t.Fatalf("an unknown ID must refuse the reload with `members/%s.json: not a member`; got exit %d:\n%s", ghost, code, out)
	}
	if _, err := os.Stat(f.cfgPath("members/" + ghost + ".json")); err != nil {
		t.Fatal("the room removed a file it refused (an unknown ID is a typo the operator fixes)")
	}
	f.down()
	f.up()
	if f.socket() == "" {
		t.Fatal("the room did not start with an unknown member's file present")
	}
	shown, errOut, _ := f.run("config", "show")
	if !strings.Contains(shown+errOut+readLogs(filepath.Join(f.teamup(), "logs")), "members/"+ghost+".json: not a member") {
		t.Errorf("the left-out file's line is not shown after start:\n%s%s", shown, errOut)
	}
}

// FUC-1m (A22): a refused start changes nothing, and no member-file problem
// ever refuses a start. An unparseable settings.json refuses before storage
// opens, so the room's database is byte-identical afterwards.
func TestFUC1mStartOrder(t *testing.T) {
	r := newS3Room(t)
	f := r.f
	db := filepath.Join(f.teamup(), "data", "room.sqlite3")
	f.down()
	hash := func() string {
		sum := sha256.New()
		for _, name := range []string{"room.sqlite3", "room.sqlite3-wal"} {
			if data, err := os.ReadFile(filepath.Join(filepath.Dir(db), name)); err == nil {
				sum.Write(data)
			}
		}
		return hex.EncodeToString(sum.Sum(nil))
	}
	before := hash()
	f.writeCfg("settings.json", "{ not json")
	out, errOut, code := f.run("server", "up", "-d")
	if code == 0 || !strings.Contains(out+errOut, "settings.json") {
		t.Fatalf("an unparseable settings.json must refuse the start naming the file; got exit %d:\n%s%s", code, out, errOut)
	}
	if after := hash(); after != before {
		t.Fatal("a refused start changed the room's database")
	}
}

// FUC-1m, never-started arm (A22; reviewer R1): a project that has never been
// started has no room.sqlite3. A broken settings.json refuses the start, and
// afterwards room.sqlite3 still does not exist: storage was never opened, so no
// migration ran. (The hashed-database arm above would pass even if storage
// opened first, because an already-migrated database stays byte-identical.)
func TestFUC1mNeverStartedProjectCreatesNoDatabase(t *testing.T) {
	f := newFixture(t)
	dataDir := filepath.Join(f.teamup(), "data")
	exists := func() []string {
		entries, _ := os.ReadDir(dataDir)
		var out []string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "room.sqlite3") {
				out = append(out, e.Name())
			}
		}
		return out
	}
	if got := exists(); len(got) != 0 {
		t.Fatalf("fixture precondition: a never-started project already has %v", got)
	}
	f.writeCfg("settings.json", "{ not json")
	out, errOut, code := f.run("server", "up", "-d")
	if code == 0 || !strings.Contains(out+errOut, "settings.json") {
		t.Fatalf("an unparseable settings.json must refuse the start naming the file; got exit %d:\n%s%s", code, out, errOut)
	}
	if got := exists(); len(got) != 0 {
		t.Fatalf("a refused start created %v: storage was opened (and migrated) before the configuration was read", got)
	}
}
