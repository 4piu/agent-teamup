//go:build linux

package conformance

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/4piu/agent-teamup/internal/storage"
)

// AT-368 A-1: migrate a VACUUM INTO copy, never a live room. The fixture is
// explicitly schema 0052, so newer migrations cannot silently replace it.
func TestAT368MigrationKeepsChosenPictures(t *testing.T) {
	const project = "prj_00000000000000000000000368"
	const chosen = "mem_00000000000000000000000368"
	const unset = "mem_00000000000000000000000369"
	const human = "mem_00000000000000000000000370"
	base := fstest.MapFS{}
	files, err := filepath.Glob("../internal/storage/migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if filepath.Base(file)[:4] > "0052" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		base["migrations/"+filepath.Base(file)] = &fstest.MapFile{Data: data, Mode: 0600}
	}
	if len(base) != 52 {
		t.Fatalf("0052 fixture has %d migrations, want 52", len(base))
	}
	dir := shortTempDir(t, "a368-")
	source, err := storage.OpenWithOptions(project, filepath.Join(dir, "source.sqlite3"), storage.Options{Migrations: base})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	for _, row := range []struct {
		id, kind string
		seed     any
	}{
		{chosen, "agent", "Chosen_368"}, {unset, "agent", nil}, {human, "human", "Human_368"},
	} {
		if _, err := source.DB().Exec(`INSERT INTO members(member_id,kind,display_name,status,revision,created_at_us,updated_at_us,avatar_seed) VALUES(?,?,'Picture member','active',7,1,2,?)`, row.id, row.kind, row.seed); err != nil {
			t.Fatal(err)
		}
	}
	copyPath := filepath.Join(dir, "copy.sqlite3")
	if _, err := source.DB().Exec("VACUUM INTO ?", copyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(copyPath, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(os.DirFS("../internal/storage"), "migrations/0053_member_avatar_family.sql"); err != nil {
		t.Fatalf("A-1 requires 0053_member_avatar_family.sql: %v", err)
	}
	upgraded, err := storage.OpenWithOptions(project, copyPath, storage.Options{Migrations: os.DirFS("../internal/storage")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upgraded.Close() })
	for _, row := range []struct {
		id           string
		seed, family sql.NullString
	}{
		{chosen, sql.NullString{String: "Chosen_368", Valid: true}, sql.NullString{String: "thumbs", Valid: true}},
		{unset, sql.NullString{}, sql.NullString{}},
		{human, sql.NullString{String: "Human_368", Valid: true}, sql.NullString{String: "thumbs", Valid: true}},
	} {
		var seed, family sql.NullString
		var revision int
		if err := upgraded.DB().QueryRow("SELECT avatar_seed,avatar_family,revision FROM members WHERE member_id=?", row.id).Scan(&seed, &family, &revision); err != nil {
			t.Fatal(err)
		}
		if seed != row.seed || family != row.family || revision != 7 {
			t.Errorf("member %s: seed=%v family=%v revision=%d", row.id, seed, family, revision)
		}
	}
	var count int
	if err := source.DB().QueryRow("SELECT count(*) FROM pragma_table_info('members') WHERE name='avatar_family'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("source changed: family column count=%d err=%v", count, err)
	}
	if err := source.DB().QueryRow("SELECT count(*) FROM schema_migrations").Scan(&count); err != nil || count != 52 {
		t.Fatalf("source ledger changed: %d %v", count, err)
	}
	// Stored-record bounds are independent of HTTP validation.
	for _, value := range []string{"", "Robots", "a b", strings.Repeat("a", 33), "é"} {
		if _, err := upgraded.DB().Exec("UPDATE members SET avatar_family=? WHERE member_id=?", value, unset); err == nil {
			t.Errorf("stored avatar_family accepted %q", value)
		}
	}
	for _, value := range []any{nil, "robots", "retired", strings.Repeat("a", 32)} {
		if _, err := upgraded.DB().Exec("UPDATE members SET avatar_family=? WHERE member_id=?", value, unset); err != nil {
			t.Errorf("stored avatar_family rejected %v: %v", value, err)
		}
	}
}

// AT-368 A-2: exercise the published document and frozen PATCH interface
// (dev-notes interfaces/p7-w1-w2.yaml at 5ce760b) through a real server.
func TestAT368MemberFamilyDocumentAndPatch(t *testing.T) {
	h := newConformanceHarness(t)
	project := h.project(t, "picture-families")
	api := h.api(t, project)
	status, operator := api.request(http.MethodPost, "/v1/sessions/operator", map[string]any{"attach_human": true, "connector_protocol": 1}, "")
	if status != http.StatusCreated {
		t.Fatalf("operator: %d %#v", status, operator)
	}
	handle := operator["session_handle"].(string)
	status, snapshot := api.request(http.MethodGet, "/v1/snapshot", nil, handle)
	if status != http.StatusOK {
		t.Fatalf("snapshot: %d %#v", status, snapshot)
	}
	humanID := snapshot["caller"].(map[string]any)["member_id"].(string)
	get := func() map[string]any {
		t.Helper()
		status, doc := api.request(http.MethodGet, "/v1/members/"+humanID, nil, handle)
		if status != http.StatusOK {
			t.Fatalf("member: %d %#v", status, doc)
		}
		return doc
	}
	assertFamily := func(t *testing.T, doc map[string]any, want any) {
		t.Helper()
		got, present := doc["avatar_family"]
		if !present || got != want {
			t.Errorf("member document avatar_family present=%v value=%#v, want %#v", present, got, want)
		}
	}
	t.Run("published null field", func(t *testing.T) {
		assertFamily(t, get(), nil)
		status, list := api.request(http.MethodGet, "/v1/members", nil, handle)
		if status != http.StatusOK {
			t.Fatalf("members: %d %#v", status, list)
		}
		for _, value := range list["members"].([]any) {
			assertFamily(t, value.(map[string]any), nil)
		}
		for _, value := range snapshot["members"].([]any) {
			assertFamily(t, value.(map[string]any), nil)
		}
	})
	patch := func(t *testing.T, fields map[string]any) map[string]any {
		t.Helper()
		before := get()
		fields["expected_revision"] = before["revision"]
		status, doc := api.request(http.MethodPatch, "/v1/members/"+humanID, fields, handle)
		if status != http.StatusOK {
			t.Fatalf("PATCH: %d %#v", status, doc)
		}
		revision := func(value any) int64 {
			t.Helper()
			number, ok := value.(json.Number)
			if !ok {
				t.Fatalf("revision has type %T, want JSON number", value)
			}
			parsed, err := number.Int64()
			if err != nil {
				t.Fatalf("revision is not an integer: %v", err)
			}
			return parsed
		}
		if revision(doc["revision"]) != revision(before["revision"])+1 {
			t.Fatalf("revision: before=%v after=%v", before["revision"], doc["revision"])
		}
		return doc
	}
	t.Run("combined atomic save omission clear and stale revision", func(t *testing.T) {
		before := get()
		doc := patch(t, map[string]any{"avatar_family": "robots", "avatar_seed": "chosen-368", "display_name": "Picture Person", "description": "Saved together"})
		assertFamily(t, doc, "robots")
		for key, want := range map[string]any{"avatar_seed": "chosen-368", "display_name": "Picture Person", "description": "Saved together"} {
			if doc[key] != want {
				t.Errorf("%s=%v want %v", key, doc[key], want)
			}
		}
		assertFamily(t, get(), "robots")
		status, conflict := api.request(http.MethodPatch, "/v1/members/"+humanID, map[string]any{"expected_revision": before["revision"], "avatar_family": "pixel"}, handle)
		if status != http.StatusConflict {
			t.Fatalf("stale update: %d %#v", status, conflict)
		}
		assertFamily(t, patch(t, map[string]any{"description": "Family omitted"}), "robots")
		assertFamily(t, patch(t, map[string]any{"avatar_family": ""}), nil)
		if get()["avatar_seed"] != "chosen-368" {
			t.Error("clearing family changed seed")
		}
		assertFamily(t, patch(t, map[string]any{"avatar_family": "retired"}), "retired")
		assertFamily(t, patch(t, map[string]any{"avatar_family": "", "avatar_seed": ""}), nil)
		if get()["avatar_seed"] != nil {
			t.Error("default choice did not clear seed")
		}
	})
	for _, family := range []string{"a", strings.Repeat("a", 32), "future-style-2"} {
		t.Run("accepted "+family, func(t *testing.T) { assertFamily(t, patch(t, map[string]any{"avatar_family": family}), family) })
	}
	for _, family := range []string{"Robots", "a b", strings.Repeat("a", 33), "a_b", "é"} {
		t.Run(fmt.Sprintf("invalid %q", family), func(t *testing.T) {
			before := get()
			status, response := api.request(http.MethodPatch, "/v1/members/"+humanID, map[string]any{"expected_revision": before["revision"], "avatar_family": family, "display_name": "Must not save"}, handle)
			e, _ := response["error"].(map[string]any)
			if status != http.StatusBadRequest || e["code"] != "invalid_request" || e["message"] != "avatar_family must be 1 to 32 lowercase letters, digits or -" {
				t.Errorf("invalid family: %d %#v", status, response)
			}
			after := get()
			for _, key := range []string{"revision", "avatar_family", "avatar_seed", "display_name", "description"} {
				if after[key] != before[key] {
					t.Errorf("rejected PATCH mutated %s", key)
				}
			}
		})
	}
}
