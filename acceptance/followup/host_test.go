//go:build acceptance

package followup

import (
	"database/sql"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sessionManagerID = "teamup.session-manager"

// sessionManagerSettings is the session manager's settings file under config/.
const sessionManagerSettings = "plugin.session-manager.json"

// installSessionManager installs and enables the real session-manager plugin
// with no worker profiles or native application.
// smSourceRepo, when set, is the checkout the session manager bundle is built from
// instead of the repository under test (USAGEWARN builds the room at the base,
// then installs the candidate over it).
var smSourceRepo string

func (f *fixture) smRoot() string {
	if smSourceRepo != "" {
		return smSourceRepo
	}
	return f.repoRoot()
}

func (f *fixture) installSessionManager() string {
	f.t.Helper()
	bundle, entry := f.sessionManagerBundle()
	install := execIn(f, entry, "install", bundle)
	if install != nil {
		f.t.Fatalf("fixture precondition: install the session manager: %v", install)
	}
	return filepath.Join(f.teamup(), "data", "host")
}

// sessionManagerBundle builds the session manager's plugin bundle folder and
// the teamup command that installs it, and installs nothing.
func (f *fixture) sessionManagerBundle() (bundle, entry string) {
	f.t.Helper()
	bundle = filepath.Join(f.root, "manager-bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		f.t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(bundle, "teamup-session-manager"), "./cmd/teamup-session-manager")
	build.Dir = filepath.Join(f.smRoot(), "plugins/session-manager")
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		f.t.Fatalf("build plugins/session-manager: %v\n%s", err, out)
	}
	f.installHeartbeatObserver(bundle)
	manifest, err := os.ReadFile(filepath.Join(f.smRoot(), "plugins", "session-manager", "manifest.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	for name, data := range map[string][]byte{"manifest.json": manifest, "THIRD_PARTY_NOTICES.txt": []byte("Controlled acceptance bundle.\n")} {
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	// The manifest may declare schema files inside the bundle (config_schemas);
	// copy the product's schemas/ directory unchanged when it exists.
	schemas := filepath.Join(f.smRoot(), "plugins", "session-manager", "schemas")
	if info, err := os.Stat(schemas); err == nil && info.IsDir() {
		err := filepath.WalkDir(schemas, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(schemas, path)
			dst := filepath.Join(bundle, "schemas", rel)
			if d.IsDir() {
				return os.MkdirAll(dst, 0o700)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(dst, data, 0o600)
		})
		if err != nil {
			f.t.Fatalf("fixture precondition: copy the host's schemas: %v", err)
		}
	}
	// The bundle also ships the product's packaged defaults, which the install
	// checks against the schema's defaults.
	defaults, err := os.ReadFile(filepath.Join(f.smRoot(), "plugins", "session-manager", "config-defaults", "settings.json"))
	if err != nil {
		f.t.Fatalf("fixture precondition: read the host's packaged defaults: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bundle, "config-defaults"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "config-defaults", "settings.json"), defaults, 0o600); err != nil {
		f.t.Fatal(err)
	}
	entry = filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(entry); err != nil {
		f.goBuild("", entry, "./cmd/teamup")
	}
	return bundle, entry
}

// The session manager's records live under data/host/, and nothing
// But its settings file is config/plugin.session-manager.json, and there is no config/plugins/ folder.
func TestHostRecordsLiveInData(t *testing.T) {
	f := newFixture(t)
	dir := f.installSessionManager()
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	f.waitFor(actionTimeout, func() bool { return len(sqliteFiles(dir)) > 0 }, "the session-manager store under "+dir)
	if _, err := os.Lstat(filepath.Join(f.teamup(), "config", sessionManagerSettings)); err != nil {
		t.Fatalf("the session manager's settings file is missing: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.teamup(), "config", "plugins")); !os.IsNotExist(err) {
		t.Fatalf("config/plugins exists: %v", err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("plugin data folder %s mode: %v %v, want 0700", dir, info, err)
	}
}

func sqliteFiles(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(d.Name(), ".sqlite3") {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// The room is stopped, the manager's store is given
// another schema version, and the start refuses it with a message naming the
// mismatch and leaves the file's SHA-256 unchanged. The test reads the start
// result, plugin status and manager log for the refusal.
func TestHostStoreWrongSchemaRefused(t *testing.T) {
	f := newFixture(t)
	dir := f.installSessionManager()
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	f.waitFor(actionTimeout, func() bool { return len(sqliteFiles(dir)) > 0 }, "the session-manager store")
	store := sqliteFiles(dir)[0]
	f.down()
	conn, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`PRAGMA user_version = 9999`); err != nil {
		t.Fatalf("fixture precondition: mark another schema version: %v", err)
	}
	_, _ = conn.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for _, side := range []string{"-wal", "-shm"} {
		_ = os.Remove(store + side)
	}
	before := sha256File(t, store)
	out, errOut, code := f.run("start")
	time.Sleep(5 * time.Second)
	status, statusErr, _ := f.run("plugin", "status", sessionManagerID, "--json")
	t.Logf("start exit %d; plugin status: %s%s", code, status, statusErr)
	if f.socket() == "" {
		t.Fatalf("the room is not running after the manager's store was refused (exit %d):\n%s%s", code, out, errOut)
	}
	statusText := strings.ToLower(status + statusErr)
	if !strings.Contains(statusText, "start_failure") && !strings.Contains(statusText, "last_failure") {
		t.Fatalf("plugin status shows neither start_failure nor last_failure for the refused store (exit %d):\n%s%s", code, status, statusErr)
	}
	if after := sha256File(t, store); after != before {
		t.Fatalf("the refused store was modified: sha256 %s -> %s", before, after)
	}
	// The manager's own error output is its stderr log under logs/plugins.
	logs := strings.ToLower(readLogs(filepath.Join(f.teamup(), "logs", "plugins")))
	if !strings.Contains(logs, "schema") && !strings.Contains(logs, "user_version") {
		t.Fatalf("logs/plugins names no schema mismatch; exit %d, logs:\n%.2000s", code, logs)
	}
}

func readLogs(dir string) string {
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := os.ReadFile(path)
			b.Write(data)
		}
		return nil
	})
	return b.String()
}
