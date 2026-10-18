package processfacts

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

type fixtureReader struct {
	rows       []rawProcess
	unreadable int
	boot       time.Time
	clockTicks uint64
}

func (f fixtureReader) Read() ([]rawProcess, int, time.Time, uint64, error) {
	ticks := f.clockTicks
	if ticks == 0 {
		ticks = 100
	}
	return f.rows, f.unreadable, f.boot, ticks, nil
}
func env(id string) []byte { return []byte("A=1\x00" + BindingEnvironment + "=" + id + "\x00") }
func TestScannerAncestryEscapeIsolationReuseAndBounds(t *testing.T) {
	boot := time.Now().Add(-time.Hour).UTC()
	binding := "bnd_0123456789abcdefghijklmnop"
	other := "bnd_other_worker_abcdefghijklmnop"
	work := "/work/a"
	reader := fixtureReader{boot: boot, unreadable: 2, rows: []rawProcess{
		{pid: 10, ppid: 1, start: 100, argv: "harness", cwd: work, environ: env(binding)},
		{pid: 11, ppid: 10, start: 110, argv: "nohup setsid server " + strings.Repeat("x", 40), cwd: work, environ: nil},
		{pid: 12, ppid: 1, start: 120, argv: "daemon", cwd: work + "/sub", environ: env(binding)},
		{pid: 13, ppid: 1, start: 130, argv: "marker only", cwd: "/work/b", environ: env(binding)},
		{pid: 14, ppid: 1, start: 140, argv: "cwd only", cwd: work, environ: nil},
		{pid: 15, ppid: 1, start: 150, argv: "other", cwd: work, environ: env(other)},
	}}
	scan := Scanner{Reader: reader, ArgvBytes: 16, CWDBytes: 8}
	got, err := scan.Scan([]Target{{BindingID: binding, Workspace: work, Adapter: "codex", Version: "none", Root: nativeprocess.Identity{PID: 10, StartTicks: 100}}})
	if err != nil {
		t.Fatal(err)
	}
	s := got[binding]
	if len(s.Rows) != 2 || s.Rows[0].PID != 11 || s.Rows[0].Relation != "descendant" || s.Rows[1].PID != 12 || s.Rows[1].Relation != "escaped" {
		t.Fatalf("rows=%+v", s.Rows)
	}
	if !s.Rows[0].Argv.Truncated || s.Rows[0].Argv.FullBytes <= len(s.Rows[0].Argv.Text) || s.Unreadable != 2 || s.Totals.Unclassified != 2 {
		t.Fatalf("snapshot=%+v", s)
	}
	// A reused root pid with different start ticks has no descendant relationship.
	got, _ = scan.Scan([]Target{{BindingID: binding, Workspace: work, Adapter: "codex", Version: "none", Root: nativeprocess.Identity{PID: 10, StartTicks: 999}}})
	s = got[binding]
	if len(s.Rows) != 2 || s.Rows[0].PID != 10 || s.Rows[0].Relation != "escaped" || s.Rows[1].PID != 12 {
		t.Fatalf("reused root rows=%+v", s.Rows)
	}
}

func TestScannerUsesReportedClockTicksAndRedactsBeforeSizing(t *testing.T) {
	boot := time.Now().UTC().Add(-20 * time.Second)
	binding := "bnd_clock_redaction_0123456789abcd"
	reader := fixtureReader{boot: boot, clockTicks: 250, rows: []rawProcess{
		{pid: 1, start: 250, argv: "root", cwd: "/w"},
		{pid: 2, ppid: 1, start: 500, argv: "tool --token topsecret --password=hunter2 Authorization: Bearer secret-auth-value", cwd: "/w"},
	}}
	got, err := (Scanner{Reader: reader, ArgvBytes: 80}).Scan([]Target{{BindingID: binding, Workspace: "/w", Adapter: "x", Version: "1", Root: nativeprocess.Identity{PID: 1, StartTicks: 250}}})
	if err != nil {
		t.Fatal(err)
	}
	row := got[binding].Rows[0]
	wantStart := boot.Add(2 * time.Second).Format(time.RFC3339Nano)
	if row.StartTime != wantStart {
		t.Fatalf("start_time=%s want %s", row.StartTime, wantStart)
	}
	if strings.Contains(row.Argv.Text, "topsecret") || strings.Contains(row.Argv.Text, "hunter2") || strings.Contains(row.Argv.Text, "secret-auth-value") || strings.Contains(row.Argv.Text, "Bearer") || row.Argv.FullBytes != len(RedactArgv(reader.rows[1].argv)) {
		t.Fatalf("unsafe argv preview=%+v", row.Argv)
	}
}

func TestPreviewMaximumBytesIsUTF8Safe(t *testing.T) {
	value := strings.Repeat("界", 6000)
	got := preview(value, 16<<10)
	if len(got.Text) > 16<<10 || !got.Truncated || got.FullBytes != len(value) {
		t.Fatalf("preview bytes=%d full=%d truncated=%v", len(got.Text), got.FullBytes, got.Truncated)
	}
	if !utf8.ValidString(got.Text) {
		t.Fatal("preview split UTF-8")
	}
}
func TestBaselineClassificationNormalizationAndSecrets(t *testing.T) {
	if got := NormalizeArgv("tool --port 8080 /tmp/run abcdefghijklmnopqrstuv /home/me/x --token=real", "/home/me"); got != "tool --port <port> <tmp> <id> <home>/x --token=<secret>" {
		t.Fatalf("normalize=%q", got)
	}
	if ValidateBaseline(Baseline{Adapter: "a", Version: "1", ModelFree: true, Helpers: []Rule{{Argv: "tool --token=real"}}}) == nil {
		t.Fatal("secret accepted")
	}
	b := Baseline{Adapter: "a", Version: "1", ModelFree: true, Helpers: []Rule{{Argv: "helper", ParentArgv: "harness"}}}
	if err := ValidateBaseline(b); err != nil {
		t.Fatal(err)
	}
	reader := fixtureReader{boot: time.Now().Add(-time.Minute), rows: []rawProcess{{pid: 1, start: 1, argv: "harness", cwd: "/w"}, {pid: 2, ppid: 1, start: 2, argv: "helper", cwd: "/w"}}}
	got, _ := (Scanner{Reader: reader, Baselines: Baselines{BaselineKey("a", "1"): b}}).Scan([]Target{{BindingID: "b", Workspace: "/w", Adapter: "a", Version: "1", Root: nativeprocess.Identity{PID: 1, StartTicks: 1}}})
	if got["b"].Rows[0].Class != "helper" || got["b"].Totals.Helpers != 1 {
		t.Fatalf("snapshot=%+v", got["b"])
	}
	baselines, err := ModelFreeBaselines()
	if err != nil || len(baselines) != 3 {
		t.Fatalf("baselines=%d err=%v", len(baselines), err)
	}
}
func TestUnknownBaselineVersionIsExplicit(t *testing.T) {
	reader := fixtureReader{boot: time.Now().Add(-time.Minute)}
	got, err := (Scanner{Reader: reader}).Scan([]Target{{BindingID: "b", Adapter: "copilot-acp"}})
	if err != nil || got["b"].ClassificationSummary == nil || *got["b"].ClassificationSummary != "helpers not classified for copilot-acp version unknown" {
		t.Fatalf("snapshot=%+v err=%v", got["b"], err)
	}
}

func TestEmbeddedCopilotBaselineClassifiesProductionShape(t *testing.T) {
	baselines, err := ModelFreeBaselines()
	if err != nil {
		t.Fatal(err)
	}
	home := "/users/alice"
	workspace := home + "/Documents/Project/agent-teamup"
	flags := "--acp --allow-all --disable-builtin-mcps --no-experimental --no-custom-instructions --no-auto-update --no-color -C " + workspace
	reader := fixtureReader{boot: time.Now().Add(-time.Minute), rows: []rawProcess{
		{pid: 1, start: 1, argv: home + "/.bun/bin/copilot " + flags, cwd: workspace},
		{pid: 2, ppid: 1, start: 2, argv: home + "/.bun/install/global/node_modules/@github/copilot-linux-x64/copilot " + flags, cwd: workspace},
	}}
	got, err := (Scanner{Reader: reader, Home: home, Baselines: baselines}).Scan([]Target{{BindingID: "b", Workspace: workspace, Adapter: "copilot-acp", Version: "1.0.95", Root: nativeprocess.Identity{PID: 1, StartTicks: 1}}})
	if err != nil || len(got["b"].Rows) != 1 || got["b"].Rows[0].Class != "helper" || got["b"].BaselineVersion == nil || *got["b"].BaselineVersion != "1.0.95" {
		t.Fatalf("snapshot=%+v err=%v", got["b"], err)
	}
	normalized := NormalizeArgvFor("tool --disable-builtin-mcps --no-custom-instructions -C "+workspace, home, workspace)
	if normalized != "tool --disable-builtin-mcps --no-custom-instructions -C <workspace>" {
		t.Fatalf("normalized=%q", normalized)
	}
}

func TestPagingOrderCursorChangeProgressAndTooLarge(t *testing.T) {
	s := Snapshot{ScanID: "one", Rows: []Row{{PID: 1}, {PID: 2}, {PID: 3}}}
	p, err := Paginate(s, 2, "")
	if err != nil || len(p.Rows) != 2 || !p.HasMore || p.NextCursor == nil {
		t.Fatalf("page=%+v err=%v", p, err)
	}
	p2, err := Paginate(s, 2, *p.NextCursor)
	if err != nil || len(p2.Rows) != 1 || p2.HasMore {
		t.Fatalf("page2=%+v err=%v", p2, err)
	}
	s.ScanID = "two"
	if _, err = Paginate(s, 2, *p.NextCursor); !errors.Is(err, ErrScanChanged) {
		t.Fatalf("scan change=%v", err)
	}
	huge := Snapshot{ScanID: "huge", Rows: []Row{{PID: 1, Argv: Preview{Text: strings.Repeat("x", ResponseBudget)}}}}
	ph, err := Paginate(huge, 1, "")
	if err != nil || ph.TooLarge == nil || len(ph.Rows) != 0 || ph.NextCursor != nil || ph.HasMore {
		t.Fatalf("too large=%+v err=%v", ph, err)
	}
}

func TestPagingBudgetIncludesFinalCursorAndFooter(t *testing.T) {
	base := Snapshot{ScanID: "boundary", Rows: []Row{{PID: 1}, {PID: 2}}}
	found := false
	for size := ResponseBudget - 1024; size < ResponseBudget; size++ {
		base.Rows[0].Argv = Preview{Text: strings.Repeat("x", size), FullBytes: size}
		withoutFooter := Page{ScanID: base.ScanID, Rows: []Row{base.Rows[0]}, Totals: base.Totals}
		raw, _ := json.Marshal(withoutFooter)
		withFooter := withoutFooter
		withFooter.HasMore = true
		cursor := EncodeCursor(base.ScanID, 1)
		withFooter.NextCursor = &cursor
		framed, _ := json.Marshal(withFooter)
		if len(raw) <= ResponseBudget && len(framed) > ResponseBudget {
			page, err := Paginate(base, 1, "")
			if err != nil || page.TooLarge == nil || len(page.Rows) != 0 || page.NextCursor == nil || !page.HasMore {
				t.Fatalf("boundary page=%+v err=%v", page, err)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatal("could not construct cursor/footer boundary")
	}
}

func TestTooLargeRowAdvancesToLaterRows(t *testing.T) {
	hostile := strings.Repeat("<\x01", 16<<10) + strings.Repeat("\\", 16<<10)
	snapshot := Snapshot{ScanID: "hostile", Rows: []Row{{PID: 1, Argv: Preview{Text: hostile, FullBytes: len(hostile)}, CWD: Preview{Text: hostile, FullBytes: len(hostile)}}, {PID: 2, Argv: Preview{Text: "reachable", FullBytes: 9}}}}
	first, err := Paginate(snapshot, 1, "")
	if err != nil || first.TooLarge == nil || first.NextCursor == nil || !first.HasMore {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := Paginate(snapshot, 1, *first.NextCursor)
	if err != nil || second.TooLarge != nil || len(second.Rows) != 1 || second.Rows[0].PID != 2 || second.HasMore {
		t.Fatalf("second=%+v err=%v", second, err)
	}
}
func TestFreshThrottleAndSummaryAge(t *testing.T) {
	c := NewCache()
	now := time.Now().UTC()
	c.now = func() time.Time { return now }
	c.Put(map[string]Snapshot{"b": {ScanID: "s", ScannedAt: now.Add(-7 * time.Second).Format(time.RFC3339Nano), Totals: Totals{Processes: 1, Unclassified: 1}, Rows: []Row{
		{PID: 10, StartTicks: 20, ElapsedSeconds: 5, Class: "process", Argv: Preview{Text: "newer-process --flag"}},
		{PID: 11, StartTicks: 10, ElapsedSeconds: 15, Class: "unclassified", Argv: Preview{Text: "older-unclassified --flag"}},
	}}})
	if c.FreshAllowed("b") {
		t.Fatal("fresh was not throttled")
	}
	now = now.Add(5 * time.Second)
	if !c.FreshAllowed("b") {
		t.Fatal("fresh remained throttled")
	}
	sum, ok := c.Summary("b")
	if !ok || sum.Processes != 1 || sum.ScanAgeSeconds != 12 || sum.OldestNonHelper == nil || sum.OldestNonHelper.Argv0 != "older-unclassified" || sum.OldestNonHelper.ElapsedSeconds != 15 {
		t.Fatalf("summary=%+v %v", sum, ok)
	}
}
