package codex

import (
	"encoding/json"
	"testing"
)

// The conformance fixture serves thread/list with the adoption parameters;
// a durable root thread in the workspace comes back as an adoptable row.
func TestListThreadsReadsOneFixturePageWithoutEffect(t *testing.T) {
	state := privateDir(t)
	workspace := privateDir(t)
	controller := launchFixture(t, state, "")
	started, err := controller.Start(testContext(t), profileStart(workspace))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.StartOnboarding(testContext(t), started.Thread.ID, "corr-list", "onboard"); err != nil {
		t.Fatal(err)
	}
	page, err := controller.ListThreads(testContext(t), workspace, nil)
	if err != nil {
		t.Fatalf("%v stderr=%s", err, controller.Stderr())
	}
	if len(page.Threads) != 1 || page.NextCursor != nil {
		t.Fatalf("page=%+v", page)
	}
	row := page.Threads[0]
	if row.ID != started.Thread.ID || row.CWD != workspace || row.UpdatedAt.IsZero() || !row.AdoptableRoot(workspace) || row.AdoptableRoot(workspace+"-other") {
		t.Fatalf("row=%+v", row)
	}
	other, err := controller.ListThreads(testContext(t), privateDir(t), nil)
	if err != nil || len(other.Threads) != 0 {
		t.Fatalf("other workspace page=%+v err=%v", other, err)
	}
}

func TestThreadSummaryAdoptsOnlyRootsEnrollAccepts(t *testing.T) {
	const id = "00000000-0000-7000-8000-000000000002"
	const workspace = "/work"
	decode := func(raw string) ThreadSummary {
		t.Helper()
		summary, err := decodeThreadSummary(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return summary
	}
	root := decode(`{"id":"` + id + `","sessionId":"` + id + `","name":null,"preview":"first message","updatedAt":1760000000,"cwd":"/work","parentThreadId":null,"source":"cli","extra":{"additive":true}}`)
	if !root.AdoptableRoot(workspace) || root.Name != "" || root.Preview != "first message" || root.UpdatedAt.Unix() != 1760000000 {
		t.Fatalf("root=%+v", root)
	}
	for name, raw := range map[string]string{
		"child":          `{"id":"` + id + `","sessionId":"` + id + `","updatedAt":1,"cwd":"/work","parentThreadId":"00000000-0000-7000-8000-000000000009","source":"cli"}`,
		"subagent":       `{"id":"` + id + `","sessionId":"` + id + `","updatedAt":1,"cwd":"/work","source":{"subAgent":"review"}}`,
		"other source":   `{"id":"` + id + `","sessionId":"` + id + `","updatedAt":1,"cwd":"/work","source":"mcp"}`,
		"other folder":   `{"id":"` + id + `","sessionId":"` + id + `","updatedAt":1,"cwd":"/work/sub","source":"cli"}`,
		"other session":  `{"id":"` + id + `","sessionId":"00000000-0000-7000-8000-000000000009","updatedAt":1,"cwd":"/work","source":"cli"}`,
		"non-canonical":  `{"id":"THREAD","sessionId":"THREAD","updatedAt":1,"cwd":"/work","source":"cli"}`,
		"symlinked path": `{"id":"` + id + `","sessionId":"` + id + `","updatedAt":1,"cwd":"/work/","source":"cli"}`,
	} {
		if decode(raw).AdoptableRoot(workspace) {
			t.Fatalf("%s row is adoptable", name)
		}
	}
	for _, raw := range []string{`{"sessionId":"x","updatedAt":1,"cwd":"/work"}`, `{"id":"` + id + `","cwd":"/work"}`, `{"id":"` + id + `","updatedAt":"yesterday","cwd":"/work"}`, `{"id":"` + id + `","updatedAt":1}`, `[]`} {
		if _, err := decodeThreadSummary(json.RawMessage(raw)); err == nil {
			t.Fatalf("malformed row accepted: %s", raw)
		}
	}
}
