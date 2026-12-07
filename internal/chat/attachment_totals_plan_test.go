package chat

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const attachmentPlanTraceEnv = "TEAMUP_ATTACHMENT_PLAN_TEST_TRACE"

func TestAttachmentTotalsQueryDoesNotWalkHistory(t *testing.T) {
	trace := os.Getenv(attachmentPlanTraceEnv)
	if trace == "" {
		runAttachmentListWithTrace(t)
		return
	}

	room := newRoomFixture(t)
	request := basicMessageRequest(room, "attachment-plan", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "file.txt", []byte("hello"))}
	mustSend(t, room, request)
	viewer := EventViewer{MemberID: room.boot.Human.ID, Kind: ViewerPerson}
	for _, scope := range []struct{ name, channel string }{
		{"room", ""}, {"channel", room.boot.Global.ID},
	} {
		t.Run(scope.name, func(t *testing.T) {
			marker := "SELECT 'attachment_plan_" + scope.name + "'"
			if _, err := room.store.DB().ExecContext(room.ctx, marker); err != nil {
				t.Fatal(err)
			}
			page, err := room.repo.ListAttachments(room.ctx, AttachmentFilter{ChannelID: scope.channel, Viewer: viewer, Order: "newest", Limit: 10})
			if err != nil || len(page.Entries) != 1 || page.TotalCount != 1 || page.TotalBytes != "5" {
				t.Fatalf("list returned %+v, %v; want one five-byte attachment", page, err)
			}
			checkAttachmentListPlans(t, trace, marker, scope.channel != "")
		})
	}
}

// The SQL tracer records statements and their query plans from the SQLite
// driver. Install it only in the child build so shipping queries run unchanged.
func runAttachmentListWithTrace(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	storage := filepath.Join(root, "internal", "storage")
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(tmp, name)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(path string) string {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	replace := func(body, before, after string) string {
		t.Helper()
		if !strings.Contains(body, before) {
			t.Fatalf("SQL trace overlay could not find %q", before)
		}
		return strings.Replace(body, before, after, 1)
	}
	storagePath := filepath.Join(storage, "storage.go")
	store := replace(read(storagePath), `sql.Open(cachedDriverName, sqliteDSN(absPath))`, `sql.Open(driverName(), sqliteDSN(absPath))`)
	_, tracer, ok := strings.Cut(read(filepath.Join(root, "acceptance", "room-ui-scale", "sqltrace.patch.txt")), "\npackage storage\n")
	if !ok {
		t.Fatal("SQL trace fixture has no driver source")
	}
	// Explain reads only and keep enough SQL to identify the page's LIMIT.
	tracer = replace(tracer, "\n\ts.explain(ctx, args)\n\tt0 := time.Now()", "\n\tt0 := time.Now()")
	tracer = replace(tracer, "\n\tif len(q) > 600 {\n\t\tq = q[:600]\n\t}", "")
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {
		storagePath:                           write("storage.go", store),
		filepath.Join(storage, "sqltrace.go"): write("sqltrace.go", "package storage\n"+tracer),
	}})
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(tmp, "trace.jsonl")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-p=2", "-overlay", write("overlay.json", string(overlay)), "-count=1", "-v",
		"-run", "^TestAttachmentTotalsQueryDoesNotWalkHistory$", "./internal/chat")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "TEAMUP_SQLTRACE="+trace, attachmentPlanTraceEnv+"="+trace)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("traced attachment list: %v\n%s", err, out)
	}
	t.Logf("traced attachment list:\n%s", out)
}

func checkAttachmentListPlans(t *testing.T, trace, marker string, singleChannel bool) {
	t.Helper()
	file, err := os.Open(trace)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	plans := make(map[string]string)
	var queries []string
	collect := false
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var entry struct {
			Query string `json:"q"`
			Plan  string `json:"plan"`
			Op    string `json:"op"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Plan != "" {
			plans[entry.Query] = entry.Plan
		}
		if entry.Op == "exec" && entry.Query == marker {
			collect = true
		}
		if collect && entry.Op == "query" {
			queries = append(queries, entry.Query)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}

	pages, tallyReads := 0, 0
	for _, query := range queries {
		if strings.HasPrefix(query, "SELECT a.attachment_id,") &&
			strings.HasSuffix(query, " ORDER BY a.accepted_sequence DESC, a.attachment_id DESC LIMIT ?") {
			pages++
			continue
		}
		plan := plans[query]
		t.Logf("totals plan: %s", plan)
		if plan == "" {
			t.Errorf("missing plan for %s", query)
			continue
		}
		for _, step := range strings.Split(plan, " | ") {
			fields := strings.Fields(step)
			if step == "SCAN CONSTANT ROW" || len(fields) < 2 || (fields[0] != "SCAN" && fields[0] != "SEARCH") {
				continue
			}
			switch fields[1] {
			case "channel_attachment_totals":
				tallyReads++
				if singleChannel && step != "SEARCH channel_attachment_totals USING PRIMARY KEY (channel_id=?)" {
					t.Errorf("selected channel did not use the tally primary key: %s", step)
				}
			case "c", "cd": // Channel visibility metadata.
			default:
				t.Errorf("totals read %s: %s", fields[1], plan)
			}
		}
	}
	if pages != 1 || tallyReads != 1 {
		t.Errorf("expected one page and one tally read, got %d page and %d tally reads", pages, tallyReads)
	}
}
