package worker

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
)

const hostV5Step = `
ALTER TABLE meta RENAME TO old_meta;
CREATE TABLE meta (
  id              INTEGER PRIMARY KEY CHECK (id = 1),
  schema_version  INTEGER NOT NULL CHECK (schema_version = 5),
  room_id         TEXT    NOT NULL,
  host_id         TEXT    NOT NULL,
  created_at_us   INTEGER NOT NULL
);
INSERT INTO meta SELECT id, 5, room_id, host_id, created_at_us FROM old_meta;
DROP TABLE old_meta;
`

func hostUpgradeFixture(t *testing.T, version int, host string) string {
	t.Helper()
	ddl := strings.Replace(hostV4DDL, "CHECK (schema_version = 4)", fmt.Sprintf("CHECK (schema_version = %d)", version), 1)
	path := filepath.Join(t.TempDir(), "host.sqlite3")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO meta VALUES(1,?,'room',?,1);
		INSERT INTO workers(member_id,adapter,folder,template_id,template_json,run_switch,state,created_at_us,updated_at_us)
		VALUES('retained','claude-stream-json','/project','template','{}','stopped','stopped',1,1);
		INSERT INTO operation(member_id,command_id,kind,args_json,phase,steps_json,snapshot_json,commit_state,started_at_us)
		VALUES('retained','command-running','start','{}','forward','[]','{}','in_flight',2);
		INSERT INTO outcomes(command_id,member_id,outcome,text,recorded_at_us)
		VALUES('command-finished','retained','done','Stopped',3)`, version, host); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hostFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func inspectHostUpgradeFixture(t *testing.T, path string, version int) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var got int
	if err := db.QueryRow("SELECT schema_version FROM meta WHERE room_id='room' AND host_id='host' AND created_at_us=1").Scan(&got); err != nil || got != version {
		t.Fatalf("schema_version in %s = %d, %v, want %d", path, got, err, version)
	}
	var folder string
	if err := db.QueryRow("SELECT folder FROM workers WHERE member_id='retained'").Scan(&folder); err != nil || folder != "/project" {
		t.Fatalf("retained worker folder = %q, %v", folder, err)
	}
	return db
}

func injectedHostV5(t *testing.T, step string) hostStoreSchema {
	t.Helper()
	return hostStoreSchema{
		version: 5,
		ddl:     strings.Replace(hostV4DDL, "CHECK (schema_version = 4)", "CHECK (schema_version = 5)", 1),
		steps:   fstest.MapFS{"host-upgrade-5.sql": {Data: []byte(step)}},
	}
}

func TestHostStoreUpgradesVersion4WithBackup(t *testing.T) {
	ctx := context.Background()
	path := hostUpgradeFixture(t, 4, "host")
	backupPath := path + ".pre-migration.bak"
	source := inspectHostUpgradeFixture(t, path, 4)
	before := snapshotHostV4(t, source)
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	schema := injectedHostV5(t, hostV5Step)
	upgraded, err := openHostStore(ctx, path, "room", "host", schema)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	inspectHostUpgradeFixture(t, path, 5)
	backup := inspectHostUpgradeFixture(t, backupPath, 4)
	adaptertest.CheckPrivateFile(t, backupPath)
	if got := snapshotHostV4(t, backup); !reflect.DeepEqual(got, before) {
		t.Fatal("backup differs from the version 4 store's structure or rows")
	}
	var integrity string
	if err := backup.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("backup integrity = %q, %v", integrity, err)
	}
	if !strings.Contains(logged.String(), "Upgraded the agents' database. A copy from before the upgrade is at "+backupPath+".") {
		t.Errorf("upgrade log = %q", logged.String())
	}
	fresh, err := openHostStore(ctx, filepath.Join(t.TempDir(), "fresh.sqlite3"), "room", "host", schema)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	assertSameHostStoreSchema(t, upgraded, fresh)
}

func snapshotHostV4(t *testing.T, db *sql.DB) struct {
	schema [][4]string
	tables map[string][][]any
} {
	t.Helper()
	schema, err := hostSchema(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	tables := make(map[string][][]any)
	for _, table := range []string{"meta", "workers", "operation", "outcomes"} {
		tables[table] = readHostFixtureRows(t, db, table)
	}
	return struct {
		schema [][4]string
		tables map[string][][]any
	}{schema, tables}
}

func readHostFixtureRows(t *testing.T, db *sql.DB, table string) [][]any {
	t.Helper()
	rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var records [][]any
	for rows.Next() {
		record := make([]any, len(columns))
		dest := make([]any, len(record))
		for i := range record {
			dest[i] = &record[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestHostStoreUpgradeFailureKeepsLastCommittedVersion(t *testing.T) {
	for _, tc := range []struct {
		name, cause string
		schema      func(*testing.T) hostStoreSchema
		version     int
	}{
		{"failed second step", "apply host upgrade 6", func(t *testing.T) hostStoreSchema {
			schema := injectedHostV5(t, hostV5Step)
			schema.version = 6
			schema.steps.(fstest.MapFS)["host-upgrade-6.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE must_rollback(id INT); THIS IS NOT SQL;")}
			return schema
		}, 5},
		{"wrong resulting structure", "upgraded schema does not match the current schema", func(t *testing.T) hostStoreSchema {
			return injectedHostV5(t, hostV5Step+"CREATE TABLE unexpected(id INT);")
		}, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := hostUpgradeFixture(t, 4, "host")
			store, err := openHostStore(context.Background(), path, "room", "host", tc.schema(t))
			if store != nil {
				store.Close()
			}
			if err == nil || !strings.HasPrefix(err.Error(), "Couldn't upgrade the agents' database: "+tc.cause) ||
				!strings.HasSuffix(err.Error(), ". Nothing was lost: a copy from before the upgrade is at "+path+".pre-migration.bak.") {
				t.Fatalf("failed upgrade: %v", err)
			}
			db := inspectHostUpgradeFixture(t, path, tc.version)
			inspectHostUpgradeFixture(t, path+".pre-migration.bak", 4)
			var tableCount int
			if err := db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='must_rollback'").Scan(&tableCount); err != nil || tableCount != 0 {
				t.Fatalf("uncommitted table count = %d, %v", tableCount, err)
			}
		})
	}
}

func TestHostStoreRefusesNewerVersionAndWrongHostUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, host, want string
		version          int
	}{
		{"newer", "host", " is from a newer Teamup. Run teamup update.", 5},
		{"below supported", "host", " can't be used by this Teamup.", 3},
		{"wrong host", "other", " can't be used by this Teamup.", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := hostUpgradeFixture(t, tc.version, tc.host)
			before := hostFileBytes(t, path)
			store, err := openHostStore(context.Background(), path, "room", "host", hostStoreSchema{version: 4, ddl: hostV4DDL})
			if store != nil {
				store.Close()
			}
			if want := "The agents' database at " + path + tc.want; err == nil || err.Error() != want {
				t.Errorf("open error = %v, want %q", err, want)
			}
			assertHostStoreNotChanged(t, path, before)
		})
	}
}

func TestHostStoreRefusesUnknownSourceStructureBeforeUpgrade(t *testing.T) {
	path := hostUpgradeFixture(t, 4, "host")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE unknown_source(value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := hostFileBytes(t, path)
	store, err := openHostStore(context.Background(), path, "room", "host", injectedHostV5(t, hostV5Step))
	if store != nil {
		store.Close()
	}
	if want := "The agents' database at " + path + " can't be used by this Teamup."; err == nil || err.Error() != want {
		t.Errorf("open unknown source: %v, want %q", err, want)
	}
	assertHostStoreNotChanged(t, path, before)
}

func TestHostStoreRefusesUnknownSourceWithoutCheckpointingWAL(t *testing.T) {
	path := hostUpgradeFixture(t, 4, "host")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLeaveUnknownHostSchemaInWAL$")
	cmd.Env = append(os.Environ(), "TEAMUP_TEST_HOST_WAL_PATH="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("leave host WAL uncheckpointed: %v\n%s", err, out)
	}
	before := hostFileBytes(t, path)
	wal := hostFileBytes(t, path+"-wal")
	if len(wal) == 0 {
		t.Fatal("host WAL was empty")
	}
	store, err := openHostStore(context.Background(), path, "room", "host", injectedHostV5(t, hostV5Step))
	if store != nil {
		store.Close()
	}
	if want := "The agents' database at " + path + " can't be used by this Teamup."; err == nil || err.Error() != want {
		t.Errorf("open unknown source: %v, want %q", err, want)
	}
	assertHostStoreNotChanged(t, path, before)
	if after, err := os.ReadFile(path + "-wal"); err != nil || !bytes.Equal(wal, after) {
		t.Errorf("host refusal altered the WAL: %v", err)
	}
}

func TestLeaveUnknownHostSchemaInWAL(t *testing.T) {
	path := os.Getenv("TEAMUP_TEST_HOST_WAL_PATH")
	if path == "" {
		return
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode = %q, %v", mode, err)
	}
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0; CREATE TABLE unknown_source(value TEXT)"); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestHostStoreEmbeddedUpgradesMatchFreshStore(t *testing.T) {
	steps, err := fs.Glob(hostSchemaSQL, "host-upgrade-*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if want := hostSchemaVersion - oldestHostSchemaVersion; len(steps) != want {
		t.Fatalf("embedded upgrade steps = %v, want %d steps for schema version %d", steps, want, hostSchemaVersion)
	}
	ctx := context.Background()
	path := hostUpgradeFixture(t, 4, "host")
	upgraded, err := OpenHostStore(ctx, path, "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	inspectHostUpgradeFixture(t, path, hostSchemaVersion)

	fresh, err := OpenHostStore(ctx, filepath.Join(t.TempDir(), "fresh.sqlite3"), "room", "host")
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	assertSameHostStoreSchema(t, upgraded, fresh)
}

func assertSameHostStoreSchema(t *testing.T, upgraded, fresh *HostStore) {
	t.Helper()
	ctx := context.Background()
	actual, err := hostSchema(ctx, upgraded.db)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := hostSchema(ctx, fresh.db)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, reference) {
		t.Fatal("upgraded store structure differs from the fresh store")
	}
}

func TestHostStoreBackupFailureLeavesDatabaseUnchanged(t *testing.T) {
	path := hostUpgradeFixture(t, 4, "host")
	before := hostFileBytes(t, path)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	probe := filepath.Join(dir, "write-probe")
	if err := os.Mkdir(probe, 0o700); err == nil {
		if err := os.Remove(probe); err != nil {
			t.Fatal(err)
		}
		t.Skip("file permissions do not prevent directory writes")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	store, err := openHostStore(context.Background(), path, "room", "host", injectedHostV5(t, hostV5Step))
	if store != nil {
		store.Close()
	}
	if err == nil || !strings.HasPrefix(err.Error(), "Couldn't upgrade the agents' database: create pre-migration backup: ") ||
		!strings.HasSuffix(err.Error(), ". Nothing was changed.") {
		t.Errorf("failed backup: %v", err)
	}
	assertHostStoreNotChanged(t, path, before)
}

func assertHostStoreNotChanged(t *testing.T, path string, before []byte) {
	t.Helper()
	if after := hostFileBytes(t, path); !bytes.Equal(before, after) {
		t.Error("database bytes changed")
	}
	if _, err := os.Stat(path + ".pre-migration.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("backup lookup = %v, want no backup", err)
	}
}
