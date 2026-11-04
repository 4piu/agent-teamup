//go:build acceptance

package scaledisk

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Scale knobs. The defaults are the contract's A-1 / A-9 numbers; a smaller
// value is only for the fail-on-base run and is named in its log.
func envInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

const mib = 1 << 20

func (f *fixture) logs() string { return filepath.Join(f.teamup(), "logs") }

func (f *fixture) projectID() string {
	f.t.Helper()
	var status struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil || status.ProjectID == "" {
		f.t.Fatalf("server status has no project_id: %v", err)
	}
	return status.ProjectID
}

func (f *fixture) roomPID() int {
	f.t.Helper()
	var status struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal([]byte(f.must("server", "status", "--json")), &status); err != nil || status.PID <= 0 {
		f.t.Fatalf("server status has no pid: %v", err)
	}
	return status.PID
}

func (f *fixture) setConfig(key, value string) { f.t.Helper(); f.must("config", "set", key, value) }

var enrolled sync.Map
var driverOnce sync.Once
var driverPath string

// driverBinary builds the tester's connector stand-in once per test run.
func (f *fixture) driverBinary() string {
	f.t.Helper()
	driverOnce.Do(func() {
		driverPath = filepath.Join(scratchParent(), "build-logdriver")
		_ = os.MkdirAll(scratchParent(), 0o700)
		_ = os.Remove(driverPath) // never reuse an earlier run's build
	})
	if _, err := os.Stat(driverPath); err != nil {
		f.goBuild(".", driverPath, "./acceptance/scaledisk/logdriver")
	}
	return driverPath
}

// driver is one running log driver process.
type driver struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	errLog string
	member string
}

// startDriver launches the connector stand-in. mode attached joins the room
// as subject; unattached writes with no member.
func (f *fixture) startDriver(mode, label, subject string, args ...string) *driver {
	f.t.Helper()
	if mode == "attached" {
		if _, done := enrolled.LoadOrStore(f.root+"/"+subject, true); !done {
			f.enroll(subject, "SD "+subject)
		}
	}
	a := []string{"-project", f.project, "-mode", mode, "-label", label}
	if subject != "" {
		a = append(a, "-subject", subject)
	}
	cmd := exec.Command(f.driverBinary(), append(a, args...)...)
	cmd.Dir, cmd.Env = f.project, f.env
	d := &driver{cmd: cmd, out: &bytes.Buffer{}, errLog: filepath.Join(f.root, "driver-"+label+".stderr")}
	cmd.Stdout = d.out
	errFile, err := os.Create(d.errLog)
	if err != nil {
		f.t.Fatal(err)
	}
	cmd.Stderr = errFile
	if err := cmd.Start(); err != nil {
		f.t.Fatalf("start driver %s: %v", label, err)
	}
	f.t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); errFile.Close() })
	return d
}

// wait returns the driver's reported last sequence and bytes.
func (d *driver) wait(t *testing.T, limit time.Duration) (last int, written int64) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- d.cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("driver failed: %v\nstdout:\n%s\nstderr file: %s", err, d.out.String(), d.errLog)
		}
	case <-time.After(limit):
		_ = d.cmd.Process.Kill()
		t.Fatalf("driver ran past %s\nstdout:\n%s", limit, d.out.String())
	}
	for _, line := range strings.Split(d.out.String(), "\n") {
		if strings.HasPrefix(line, "MEMBER ") {
			d.member = strings.TrimPrefix(line, "MEMBER ")
		}
		if strings.HasPrefix(line, "DONE ") {
			if _, err := fmt.Sscanf(line, "DONE %d %d", &last, &written); err == nil {
				return last, written
			}
		}
	}
	t.Fatalf("driver printed no DONE line:\n%s", d.out.String())
	return 0, 0
}

// rotated lists a log's current file and its rotated names <file>.<n>, with n
// in ascending order; the current file is first.
func rotated(t *testing.T, current string) []string {
	t.Helper()
	files := []string{}
	if _, err := os.Lstat(current); err == nil {
		files = append(files, current)
	}
	match, _ := filepath.Glob(current + ".*")
	type numbered struct {
		n    int
		path string
	}
	var rot []numbered
	for _, m := range match {
		n, err := strconv.Atoi(strings.TrimPrefix(m, current+"."))
		if err != nil {
			t.Fatalf("unexpected sibling %s of %s", m, current)
		}
		rot = append(rot, numbered{n, m})
	}
	sort.Slice(rot, func(i, j int) bool { return rot[i].n < rot[j].n })
	for _, r := range rot {
		files = append(files, r.path)
	}
	return files
}

var seqLine = regexp.MustCompile(`(?:^| )([A-Za-z0-9_.:-]+) (\d{8}) x*$`)

// sequences reads every whole "<label> <seq> xxx" line across a log's files,
// oldest file first (highest rotation number to the current file), and returns
// the sequence numbers per label in file order. A line that mixes bytes or is
// cut is reported through bad.
func sequences(t *testing.T, current string) (seqs map[string][]int, bad []string) {
	t.Helper()
	seqs = map[string][]int{}
	files := rotated(t, current)
	for i := len(files) - 1; i >= 0; i-- {
		file, err := os.Open(files[i])
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReaderSize(file, 1<<20)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				if !strings.HasSuffix(line, "\n") {
					bad = append(bad, files[i]+": last line has no newline: "+trunc(line))
				} else if m := seqLine.FindStringSubmatch(strings.TrimSuffix(line, "\n")); m != nil {
					n, _ := strconv.Atoi(m[2])
					seqs[m[1]] = append(seqs[m[1]], n)
				} else {
					bad = append(bad, files[i]+": "+trunc(line))
				}
			}
			if err != nil {
				break
			}
		}
		file.Close()
	}
	return seqs, bad
}

func trunc(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// contiguousTo checks seqs is strictly consecutive and ends at last.
func contiguousTo(seqs []int, last int) error {
	if len(seqs) == 0 {
		return fmt.Errorf("no lines")
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			return fmt.Errorf("sequence jumps %d -> %d", seqs[i-1], seqs[i])
		}
	}
	if seqs[len(seqs)-1] != last {
		return fmt.Errorf("ends at %d, want %d", seqs[len(seqs)-1], last)
	}
	return nil
}

// checkRotation asserts the shape R-1/R-2 give: at most keep+1 files, each at
// most max bytes (plus slack for one over-long line), mode 0600.
func checkRotation(t *testing.T, current string, keep int, max int64, slack int64) {
	t.Helper()
	files := rotated(t, current)
	if len(files) > keep+1 {
		t.Errorf("%s has %d files, want at most %d: %v", current, len(files), keep+1, files)
	}
	for _, name := range files {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > max+slack {
			t.Errorf("%s is %d bytes, over log_max_bytes %d", name, info.Size(), max)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", name, info.Mode().Perm())
		}
	}
}

// --- the log-writing plugin -----------------------------------------------

type logPlugin struct {
	f     *fixture
	id    string
	state string
}

// installLogPlugin builds and installs the tester's stderr-writing service
// through the normal plugin install, as the P2 fixture service is.
func (f *fixture) installLogPlugin(pluginID string) *logPlugin {
	f.t.Helper()
	lp := &logPlugin{f: f, id: pluginID, state: filepath.Join(f.root, "plugin-"+pluginID, "state")}
	bundle := filepath.Join(f.root, "plugin-"+pluginID, "bundle")
	for _, d := range []string{filepath.Join(bundle, "config-defaults"), lp.state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			f.t.Fatal(err)
		}
	}
	f.goBuild(".", filepath.Join(bundle, "teamup-sd-logplugin"), "./acceptance/scaledisk/logplugin")
	manifest, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance", "scaledisk", "logplugin", "manifest.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	manifest = []byte(strings.ReplaceAll(string(manifest), "sd.logplugin", pluginID))
	if err := os.MkdirAll(filepath.Join(bundle, "schemas"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance", "scaledisk", "logplugin", "plugin.schema.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "schemas", "plugin.schema.json"), schema, 0o600); err != nil {
		f.t.Fatal(err)
	}
	defaults, _ := json.Marshal(map[string]any{"state_dir": lp.state})
	for name, data := range map[string][]byte{"manifest.json": manifest, "THIRD_PARTY_NOTICES.txt": []byte("Test fixture has no third-party dependencies.\n"), "config-defaults/settings.json": defaults} {
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	install := exec.Command(f.entry(), "install", bundle)
	install.Dir, install.Env = f.project, f.env
	if out, err := install.CombinedOutput(); err != nil {
		f.t.Fatalf("fixture precondition: install log plugin: %v\n%s", err, out)
	}
	// The room reads a plugin's configuration file when it starts.
	if f.socket() != "" {
		f.restart()
	}
	return lp
}

// entry builds the `teamup` entry manager (cmd/teamup) once per fixture.
func (f *fixture) entry() string {
	manager := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(manager); err != nil {
		f.goBuild(".", manager, "./cmd/teamup")
	}
	return manager
}

func (lp *logPlugin) enable() {
	lp.f.must("plugin", "enable", lp.id, "--json")
	lp.f.waitFor(30*time.Second, func() bool { _, err := os.Stat(filepath.Join(lp.state, "ledger.jsonl")); return err == nil }, "log plugin running")
}

func (lp *logPlugin) stderrLog() string {
	return filepath.Join(lp.f.logs(), "plugins", lp.id+".stderr.log")
}

func (lp *logPlugin) acks() int {
	data, _ := os.ReadFile(filepath.Join(lp.state, "ack"))
	return strings.Count(string(data), "\n")
}

// send appends one command and waits until the plugin acknowledges it.
func (lp *logPlugin) send(limit time.Duration, cmd map[string]any) {
	lp.f.t.Helper()
	before := lp.acks()
	data, _ := json.Marshal(cmd)
	file, err := os.OpenFile(filepath.Join(lp.state, "cmd"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		lp.f.t.Fatal(err)
	}
	_, _ = file.Write(append(data, '\n'))
	file.Close()
	if cmd["op"] == "panic" {
		return
	}
	lp.f.waitFor(limit, func() bool { return lp.acks() > before }, fmt.Sprintf("log plugin acknowledgement of %v", cmd["op"]))
}

// --- attachments and backups ------------------------------------------------

func (f *fixture) defaultBackups() string {
	return filepath.Join(f.env2("HOME"), ".local", "share", "teamup", "backups", f.projectID())
}

// backupDirs lists the stamp-named folders in the default folder, oldest first.
func (f *fixture) backupDirs() []string {
	f.t.Helper()
	entries, err := os.ReadDir(f.defaultBackups())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func (f *fixture) attachmentsDir() string { return filepath.Join(f.teamup(), "data", "attachments") }

// inode returns the device and inode of path.
func inode(t *testing.T, path string) (uint64, uint64) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return uint64(st.Dev), st.Ino
}

func duBytes(t *testing.T, dir string) int64 {
	t.Helper()
	out, err := exec.Command("du", "-s", "--block-size=1", dir).Output()
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.ParseInt(strings.Fields(string(out))[0], 10, 64)
	return n
}

type backupManifest struct {
	FormatVersion int    `json:"format_version"`
	ProjectID     string `json:"project_id"`
	BackupKind    string `json:"backup_kind"`
	Files         []struct {
		Path   string `json:"path"`
		Status string `json:"status"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
	} `json:"files"`
}

func readManifest(t *testing.T, dir string) backupManifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatalf("no manifest in %s: %v", dir, err)
	}
	var m backupManifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("manifest of %s: %v", dir, err)
	}
	return m
}

// verifyBackup checks every ok entry's bytes against its manifest hash.
func verifyBackup(t *testing.T, dir string) backupManifest {
	t.Helper()
	m := readManifest(t, dir)
	for _, e := range m.Files {
		if e.Status != "ok" {
			continue
		}
		sum, err := fileSHA(filepath.Join(dir, filepath.FromSlash(e.Path)))
		if err != nil || sum != e.SHA256 {
			t.Fatalf("%s: %s hash %s (%v), manifest %s", dir, e.Path, sum, err, e.SHA256)
		}
	}
	return m
}

// seedAttachments sends n messages that carry distinct files of size bytes
// through the real send route (waiting out rate limits) and returns the
// attachment IDs.
func (f *fixture) seedAttachments(n, size int, tag string) []string {
	f.t.Helper()
	op := f.sender()
	channel := f.channelID(op)
	to := f.enroll("sd-sink-"+tag, "sd-sink-"+tag)
	var ids []string
	for i := 0; i < n; i++ {
		data := make([]byte, size)
		copy(data, fmt.Sprintf("%s-%06d-", tag, i))
		for j := 24; j < size; j += 4096 {
			data[j] = byte(i + j)
		}
		for attempt := 0; ; attempt++ {
			m, status, retry, raw, err := f.postAttempt(op, channel, to, fmt.Sprintf("%s %d", tag, i), data, "")
			if err != nil {
				f.t.Fatal(err)
			}
			if status == http.StatusCreated {
				for _, a := range m.Attachments {
					ids = append(ids, a)
				}
				break
			}
			if status != http.StatusTooManyRequests || attempt > 200 {
				f.t.Fatalf("seed attachment %s %d: %d %s", tag, i, status, raw)
			}
			time.Sleep(max(retry, 100*time.Millisecond))
		}
	}
	return ids
}
