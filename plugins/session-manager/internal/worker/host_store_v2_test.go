package worker

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// A real predecessor DDL is kept as a fixture: refusal must preserve the
// owner's unsupported store, including its schema and rows.
func TestHostStoreV2RefusesV1Unchanged(t *testing.T) {
	ddl, err := os.ReadFile("testdata/host-store-v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "v1.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(string(ddl) + `; INSERT INTO meta VALUES(1,1,'room','host',1)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenHostStore(context.Background(), path, "room", "host")
	if s != nil {
		s.Close()
	}
	if want := "The agents' database at " + path + " can't be used by this Teamup."; err == nil || err.Error() != want {
		t.Fatalf("v1 open error = %v, want %q", err, want)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("unsupported v1 store was modified")
	}
}

func TestHostStoreV2AutocompactRoundTrip(t *testing.T) {
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.Autocompact = int64ptr(200000)
	w.LaunchAutocompact = int64ptr(150000)
	w.LaunchNonce = stringPtr("nonce")
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.loadWorker(context.Background(), w.MemberID)
	if err != nil || got.Autocompact == nil || *got.Autocompact != 200000 || got.LaunchAutocompact == nil || *got.LaunchAutocompact != 150000 {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for _, column := range []string{"autocompact", "launch_autocompact"} {
		if _, err := s.db.Exec(`UPDATE workers SET ` + column + `=0`); err == nil {
			t.Errorf("%s allowed zero", column)
		}
	}
}
