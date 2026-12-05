// Package processfacts observes local processes belonging to managed workers.
package processfacts

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

const (
	BindingEnvironment  = "TEAMUP_BINDING_ID"
	DefaultPreviewBytes = 1024
	DefaultLimit        = 50
	MaximumLimit        = 200
	ResponseBudget      = 64 << 10
)

var (
	ErrInvalidCursor = errors.New("invalid process cursor")
	ErrScanChanged   = errors.New("process scan changed")
)

type Target struct {
	BindingID, Workspace, Adapter, Version string
	Root                                   nativeprocess.Identity
}
type Preview struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	FullBytes int    `json:"full_bytes"`
}
type Row struct {
	PID            int     `json:"pid"`
	StartTicks     uint64  `json:"-"`
	StartTime      string  `json:"start_time"`
	ElapsedSeconds int64   `json:"elapsed_seconds"`
	Argv           Preview `json:"argv"`
	CWD            Preview `json:"cwd"`
	Relation       string  `json:"relation"`
	Class          string  `json:"class"`
}
type Totals struct {
	Processes    int `json:"processes"`
	Unclassified int `json:"unclassified"`
	Helpers      int `json:"helpers"`
}
type Snapshot struct {
	ScanID                string  `json:"scan_id"`
	ScannedAt             string  `json:"scanned_at"`
	OS                    string  `json:"os"`
	BaselineVersion       *string `json:"baseline_version"`
	Rows                  []Row   `json:"rows"`
	Unreadable            int     `json:"unreadable"`
	Totals                Totals  `json:"totals"`
	ClassificationSummary *string `json:"classification_summary,omitempty"`
}
type Page struct {
	ScanID                string    `json:"scan_id"`
	ScannedAt             string    `json:"scanned_at"`
	OS                    string    `json:"os"`
	BaselineVersion       *string   `json:"baseline_version"`
	Rows                  []Row     `json:"rows"`
	Unreadable            int       `json:"unreadable"`
	Totals                Totals    `json:"totals"`
	NextCursor            *string   `json:"next_cursor"`
	HasMore               bool      `json:"has_more"`
	ClassificationSummary *string   `json:"classification_summary,omitempty"`
	TooLarge              *TooLarge `json:"too_large,omitempty"`
}
type TooLarge struct {
	Bytes  int `json:"bytes"`
	Budget int `json:"budget"`
}
type Summary struct {
	Processes         int             `json:"processes"`
	Unclassified      int             `json:"unclassified"`
	Helpers           int             `json:"helpers"`
	ScannedAt         string          `json:"scanned_at"`
	ScanAgeSeconds    int64           `json:"scan_age_seconds"`
	StaleAfterSeconds int64           `json:"stale_after_seconds"`
	OldestNonHelper   *ProcessPreview `json:"oldest_non_helper,omitempty"`
}
type ProcessPreview struct {
	Argv0          string `json:"argv0"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
}

type rawProcess struct {
	pid, ppid int
	start     uint64
	argv, cwd string
	// exe is the canonical executable path; empty when /proc/<pid>/exe cannot be read or resolved.
	exe     string
	environ []byte
}
type Reader interface {
	Read() ([]rawProcess, int, time.Time, uint64, error)
}
type LinuxReader struct {
	Proc string
	UID  int
}

func (r LinuxReader) Read() ([]rawProcess, int, time.Time, uint64, error) {
	root := r.Proc
	if root == "" {
		root = "/proc"
	}
	uid := r.UID
	if uid == 0 {
		uid = os.Getuid()
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0, time.Time{}, 0, err
	}
	boot, err := bootTime(root)
	if err != nil {
		return nil, 0, time.Time{}, 0, err
	}
	clockTicks, err := clockTicksPerSecond(root)
	if err != nil {
		return nil, 0, time.Time{}, 0, err
	}
	rows := make([]rawProcess, 0, len(entries))
	unreadable := 0
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		base := filepath.Join(root, e.Name())
		info, err := os.Stat(base)
		if err != nil {
			unreadable++
			continue
		}
		if st, ok := info.Sys().(interface{ Uid() uint32 }); ok && int(st.Uid()) != uid {
			continue
		}
		// os.FileInfo's concrete syscall.Stat_t is deliberately avoided here; status gives a portable Linux uid.
		status, err := os.ReadFile(filepath.Join(base, "status"))
		if err != nil || !sameUID(status, uid) {
			if err != nil {
				unreadable++
			}
			continue
		}
		stat, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil {
			unreadable++
			continue
		}
		ppid, start, err := parseStat(stat)
		if err != nil {
			unreadable++
			continue
		}
		cmd, err1 := os.ReadFile(filepath.Join(base, "cmdline"))
		cwd, err2 := os.Readlink(filepath.Join(base, "cwd"))
		env, err3 := os.ReadFile(filepath.Join(base, "environ"))
		if err1 != nil || err2 != nil || err3 != nil {
			unreadable++
			continue
		}
		exe, _ := CanonicalExecutable(filepath.Join(base, "exe"))
		rows = append(rows, rawProcess{pid: pid, ppid: ppid, start: start, exe: exe, argv: strings.TrimSuffix(strings.ReplaceAll(string(cmd), "\x00", " "), " "), cwd: cwd, environ: env})
	}
	return rows, unreadable, boot, clockTicks, nil
}

// CanonicalExecutable resolves an executable link (such as /proc/<pid>/exe) or path to its canonical absolute path.
func CanonicalExecutable(link string) (string, error) {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", err
	}
	return filepath.Clean(target), nil
}

func clockTicksPerSecond(proc string) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(proc, "self", "auxv"))
	if err != nil {
		return 0, err
	}
	word := 8
	if strconv.IntSize == 32 {
		word = 4
	}
	step := word * 2
	for offset := 0; offset+step <= len(data); offset += step {
		var tag, value uint64
		if word == 8 {
			tag = binary.NativeEndian.Uint64(data[offset:])
			value = binary.NativeEndian.Uint64(data[offset+word:])
		} else {
			tag = uint64(binary.NativeEndian.Uint32(data[offset:]))
			value = uint64(binary.NativeEndian.Uint32(data[offset+word:]))
		}
		if tag == 17 {
			if value == 0 {
				return 0, errors.New("invalid AT_CLKTCK")
			}
			return value, nil
		}
		if tag == 0 {
			break
		}
	}
	return 0, errors.New("AT_CLKTCK unavailable")
}

func sameUID(status []byte, uid int) bool {
	for _, l := range bytes.Split(status, []byte{'\n'}) {
		if bytes.HasPrefix(l, []byte("Uid:")) {
			f := bytes.Fields(l)
			return len(f) > 1 && string(f[1]) == strconv.Itoa(uid)
		}
	}
	return false
}
func parseStat(b []byte) (int, uint64, error) {
	end := bytes.LastIndexByte(b, ')')
	if end < 0 {
		return 0, 0, errors.New("stat")
	}
	f := bytes.Fields(b[end+1:])
	if len(f) < 20 {
		return 0, 0, errors.New("stat")
	}
	p, e := strconv.Atoi(string(f[1]))
	if e != nil {
		return 0, 0, e
	}
	s, e := strconv.ParseUint(string(f[19]), 10, 64)
	return p, s, e
}
func bootTime(root string) (time.Time, error) {
	b, e := os.ReadFile(filepath.Join(root, "stat"))
	if e != nil {
		return time.Time{}, e
	}
	for _, l := range bytes.Split(b, []byte{'\n'}) {
		if bytes.HasPrefix(l, []byte("btime ")) {
			n, e := strconv.ParseInt(strings.TrimSpace(string(l[6:])), 10, 64)
			return time.Unix(n, 0).UTC(), e
		}
	}
	return time.Time{}, errors.New("btime unavailable")
}

type Baseline struct {
	Adapter   string `json:"adapter"`
	Version   string `json:"version"`
	ModelFree bool   `json:"model_free"`
	Helpers   []Rule `json:"helpers"`
}
type Rule struct {
	Argv       string `json:"argv"`
	ParentArgv string `json:"parent_argv,omitempty"`
}
type Baselines map[string]Baseline

func BaselineKey(adapter, version string) string { return adapter + "@" + version }
func ValidateBaseline(b Baseline) error {
	if b.Adapter == "" || b.Version == "" || !b.ModelFree {
		return errors.New("baseline identity required")
	}
	for _, r := range b.Helpers {
		if r.Argv == "" || secretPattern(r.Argv+r.ParentArgv) {
			return errors.New("baseline contains empty or secret-bearing shape")
		}
	}
	return nil
}

//go:embed baselines/*
var baselineFiles embed.FS

func ModelFreeBaselines() (Baselines, error) {
	entries, err := baselineFiles.ReadDir("baselines")
	if err != nil {
		return nil, err
	}
	result := Baselines{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := baselineFiles.ReadFile("baselines/" + entry.Name())
		if err != nil {
			return nil, err
		}
		var baseline Baseline
		if err = json.Unmarshal(data, &baseline); err != nil {
			return nil, err
		}
		if err = ValidateBaseline(baseline); err != nil {
			return nil, fmt.Errorf("baseline %s: %w", entry.Name(), err)
		}
		key := BaselineKey(baseline.Adapter, baseline.Version)
		if _, exists := result[key]; exists {
			return nil, errors.New("duplicate baseline")
		}
		result[key] = baseline
	}
	return result, nil
}
func secretPattern(s string) bool {
	l := strings.ToLower(s)
	for _, x := range []string{"bearer ", "authorization:", "api_key=", "apikey=", "token=", "password=", "secret="} {
		if strings.Contains(l, x) && !strings.Contains(l, "<secret>") {
			return true
		}
	}
	return false
}
func NormalizeArgv(s, home string) string { return NormalizeArgvFor(s, home, "") }

func NormalizeArgvFor(s, home, workspace string) string {
	fields := strings.Fields(s)
	for i, v := range fields {
		switch {
		case secretArgument(v):
			if strings.Contains(v, "=") {
				fields[i] = strings.SplitN(v, "=", 2)[0] + "=<secret>"
			} else {
				fields[i] = "<secret>"
				if i+1 < len(fields) {
					fields[i+1] = "<secret>"
				}
			}
		case workspace != "" && strings.Contains(v, workspace):
			fields[i] = strings.ReplaceAll(v, workspace, "<workspace>")
		case home != "" && strings.Contains(v, home):
			fields[i] = strings.ReplaceAll(v, home, "<home>")
		case strings.HasPrefix(v, "/tmp/"):
			fields[i] = "<tmp>"
		case strings.HasPrefix(v, "--port=") && isPort(strings.TrimPrefix(v, "--port=")):
			fields[i] = "--port=<port>"
		case isPort(v):
			fields[i] = "<port>"
		case looksID(v):
			fields[i] = "<id>"
		}
	}
	return strings.Join(fields, " ")
}

func secretArgument(v string) bool {
	l := strings.ToLower(v)
	for _, name := range []string{"token", "password", "secret", "api-key", "api_key", "authorization"} {
		if l == "--"+name || strings.HasPrefix(l, "--"+name+"=") {
			return true
		}
	}
	return false
}
func isPort(v string) bool {
	n, e := strconv.Atoi(strings.TrimPrefix(v, ":"))
	return e == nil && n > 0 && n < 65536
}
func looksID(v string) bool {
	return len(v) >= 20 && !strings.HasPrefix(v, "-") && !strings.ContainsRune(v, '/')
}

type Scanner struct {
	Reader              Reader
	Baselines           Baselines
	Home                string
	ArgvBytes, CWDBytes int
	// HelperExecutables are canonical executable paths whose processes are Teamup's own helpers, matched exactly
	// by /proc/<pid>/exe and never by argv.
	HelperExecutables []string
}

func (s Scanner) Scan(targets []Target) (map[string]Snapshot, error) {
	if s.Reader == nil {
		return nil, errors.New("process reader required")
	}
	home := s.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	ps, unreadable, boot, clockTicks, err := s.Reader.Read()
	if err != nil {
		return nil, err
	}
	if clockTicks == 0 {
		return nil, errors.New("clock ticks unavailable")
	}
	now := time.Now().UTC()
	out := make(map[string]Snapshot, len(targets))
	byParent := map[int][]rawProcess{}
	byPID := map[int]rawProcess{}
	for _, p := range ps {
		byParent[p.ppid] = append(byParent[p.ppid], p)
		byPID[p.pid] = p
	}
	for _, t := range targets {
		snap := Snapshot{ScanID: newScanID(t.BindingID, now), ScannedAt: now.Format(time.RFC3339Nano), OS: runtime.GOOS, Rows: []Row{}, Unreadable: unreadable}
		descendants := map[int]bool{}
		if root, ok := byPID[t.Root.PID]; ok && root.start == t.Root.StartTicks {
			q := []int{root.pid}
			for len(q) > 0 {
				x := q[0]
				q = q[1:]
				for _, p := range byParent[x] {
					if !descendants[p.pid] {
						descendants[p.pid] = true
						q = append(q, p.pid)
					}
				}
			}
		}
		baseline, hasBaseline := s.Baselines[BaselineKey(t.Adapter, t.Version)]
		if hasBaseline {
			v := baseline.Version
			snap.BaselineVersion = &v
		} else {
			version := t.Version
			if version == "" {
				version = "version unknown"
			}
			m := "helpers not classified for " + t.Adapter + " " + version
			snap.ClassificationSummary = &m
		}
		for _, p := range ps {
			if p.pid == t.Root.PID && p.start == t.Root.StartTicks {
				continue
			}
			rel := ""
			if descendants[p.pid] {
				rel = "descendant"
			} else if exactMarker(p.environ, t.BindingID) && within(p.cwd, t.Workspace) {
				rel = "escaped"
			}
			if rel == "" {
				continue
			}
			class := "unclassified"
			if s.helperExecutable(p) {
				class = "helper"
			} else if hasBaseline {
				class = "process"
				// A Teamup program is a helper only by its exact executable; a baseline rule matching its argv would let any
				// process that names itself like one pass.
				if !namesTeamupProgram(p.argv) && helperMatch(p, byPID, baseline, home, t.Workspace) {
					class = "helper"
				}
			}
			started := boot.Add(time.Duration(p.start/clockTicks)*time.Second +
				time.Duration(p.start%clockTicks)*time.Second/time.Duration(clockTicks))
			redactedArgv := RedactArgv(p.argv)
			row := Row{PID: p.pid, StartTicks: p.start, StartTime: started.Format(time.RFC3339Nano), ElapsedSeconds: max64(0, int64(now.Sub(started)/time.Second)), Argv: preview(redactedArgv, choose(s.ArgvBytes)), CWD: preview(p.cwd, choose(s.CWDBytes)), Relation: rel, Class: class}
			snap.Rows = append(snap.Rows, row)
			switch class {
			case "process":
				snap.Totals.Processes++
			case "helper":
				snap.Totals.Helpers++
			default:
				snap.Totals.Unclassified++
			}
		}
		sort.Slice(snap.Rows, func(i, j int) bool {
			a, b := snap.Rows[i], snap.Rows[j]
			rank := func(c string) int {
				if c == "process" {
					return 0
				}
				if c == "unclassified" {
					return 1
				}
				return 2
			}
			if rank(a.Class) != rank(b.Class) {
				return rank(a.Class) < rank(b.Class)
			}
			if a.StartTicks != b.StartTicks {
				return a.StartTicks < b.StartTicks
			}
			return a.PID < b.PID
		})
		out[t.BindingID] = snap
	}
	return out, nil
}
func choose(n int) int {
	if n <= 0 {
		return DefaultPreviewBytes
	}
	return n
}
func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
func exactMarker(env []byte, id string) bool {
	want := BindingEnvironment + "=" + id
	for _, v := range bytes.Split(env, []byte{0}) {
		if string(v) == want {
			return true
		}
	}
	return false
}
func within(cwd, root string) bool {
	if cwd == "" || root == "" {
		return false
	}
	rel, e := filepath.Rel(root, cwd)
	return e == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
func preview(v string, n int) Preview {
	full := len(v)
	if full <= n {
		return Preview{Text: v, FullBytes: full}
	}
	b := []byte(v)[:n]
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return Preview{Text: string(b), Truncated: true, FullBytes: full}
}

// RedactArgv removes recognized credential values before any sizing or output.
func RedactArgv(value string) string {
	fields := strings.Fields(value)
	redactNext := 0
	for i, field := range fields {
		lower := strings.ToLower(field)
		if redactNext > 0 {
			fields[i] = "<secret>"
			redactNext--
			continue
		}
		if secretArgument(field) {
			if strings.Contains(field, "=") {
				fields[i] = strings.SplitN(field, "=", 2)[0] + "=<secret>"
			} else {
				redactNext = 1
			}
			continue
		}
		if strings.HasSuffix(lower, "authorization:") || lower == "authorization" {
			fields[i] = "Authorization:<secret>"
			redactNext = 2
			continue
		}
		for _, prefix := range []string{"token=", "password=", "secret=", "api_key=", "apikey=", "authorization="} {
			if strings.HasPrefix(lower, prefix) {
				fields[i] = strings.SplitN(field, "=", 2)[0] + "=<secret>"
				break
			}
		}
	}
	return strings.Join(fields, " ")
}

// namesTeamupProgram reports whether the first word of argv is the base name of a Teamup executable.
func namesTeamupProgram(argv string) bool {
	fields := strings.Fields(argv)
	if len(fields) == 0 {
		return false
	}
	switch filepath.Base(fields[0]) {
	case "teamup-session-manager", "teamup-core", "teamup":
		return true
	}
	return false
}

func (s Scanner) helperExecutable(p rawProcess) bool {
	if p.exe == "" {
		return false
	}
	for _, path := range s.HelperExecutables {
		if path != "" && p.exe == path {
			return true
		}
	}
	return false
}

func helperMatch(p rawProcess, all map[int]rawProcess, b Baseline, home, workspace string) bool {
	a := NormalizeArgvFor(p.argv, home, workspace)
	parent := NormalizeArgvFor(all[p.ppid].argv, home, workspace)
	for _, r := range b.Helpers {
		if a == r.Argv && (r.ParentArgv == "" || parent == r.ParentArgv) {
			return true
		}
	}
	return false
}
func newScanID(binding string, t time.Time) string {
	h := sha256.Sum256([]byte(binding + "\x00" + t.Format(time.RFC3339Nano)))
	return "scn_" + base64.RawURLEncoding.EncodeToString(h[:16])
}

type Cache struct {
	mu        sync.RWMutex
	latest    map[string]Snapshot
	lastFresh map[string]time.Time
	now       func() time.Time
}

func NewCache() *Cache {
	return &Cache{latest: map[string]Snapshot{}, lastFresh: map[string]time.Time{}, now: time.Now}
}
func (c *Cache) Put(all map[string]Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range all {
		c.latest[k] = v
		c.lastFresh[k] = c.now()
	}
}

func (c *Cache) Replace(all map[string]Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = make(map[string]Snapshot, len(all))
	for k, v := range all {
		c.latest[k] = v
		c.lastFresh[k] = c.now()
	}
}
func (c *Cache) Delete(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.latest, id)
	delete(c.lastFresh, id)
}
func (c *Cache) Get(id string) (Snapshot, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.latest[id]
	return v, ok
}
func (c *Cache) FreshAllowed(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now().Sub(c.lastFresh[id]) >= 5*time.Second
}
func (c *Cache) Summary(id string) (Summary, bool) {
	s, ok := c.Get(id)
	if !ok {
		return Summary{}, false
	}
	at, e := time.Parse(time.RFC3339Nano, s.ScannedAt)
	if e != nil {
		return Summary{}, false
	}
	var oldest *Row
	for i := range s.Rows {
		row := &s.Rows[i]
		if row.Class == "helper" || (oldest != nil && (row.StartTicks > oldest.StartTicks || row.StartTicks == oldest.StartTicks && row.PID >= oldest.PID)) {
			continue
		}
		oldest = row
	}
	var preview *ProcessPreview
	if oldest != nil {
		argv0 := "process"
		if fields := strings.Fields(oldest.Argv.Text); len(fields) > 0 {
			argv0 = fields[0]
		}
		preview = &ProcessPreview{Argv0: argv0, ElapsedSeconds: oldest.ElapsedSeconds}
	}
	return Summary{Processes: s.Totals.Processes, Unclassified: s.Totals.Unclassified, Helpers: s.Totals.Helpers, ScannedAt: s.ScannedAt, ScanAgeSeconds: max64(0, int64(c.now().Sub(at)/time.Second)), OldestNonHelper: preview}, true
}

type cursor struct {
	ScanID   string `json:"s"`
	Position int    `json:"p"`
}

func EncodeCursor(scan string, pos int) string {
	b, _ := json.Marshal(cursor{scan, pos})
	return base64.RawURLEncoding.EncodeToString(b)
}
func DecodeCursor(v string) (cursor, error) {
	var c cursor
	b, e := base64.RawURLEncoding.DecodeString(v)
	if e != nil {
		return c, e
	}
	e = json.Unmarshal(b, &c)
	if e != nil || c.ScanID == "" || c.Position < 0 {
		return c, errors.New("invalid cursor")
	}
	return c, nil
}
func Paginate(s Snapshot, limit int, encoded string) (Page, error) {
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaximumLimit {
		return Page{}, errors.New("invalid limit")
	}
	pos := 0
	if encoded != "" {
		c, e := DecodeCursor(encoded)
		if e != nil {
			return Page{}, ErrInvalidCursor
		}
		if c.ScanID != s.ScanID {
			return Page{}, ErrScanChanged
		}
		pos = c.Position
	}
	if pos > len(s.Rows) {
		return Page{}, ErrInvalidCursor
	}
	p := Page{ScanID: s.ScanID, ScannedAt: s.ScannedAt, OS: s.OS, BaselineVersion: s.BaselineVersion, Rows: []Row{}, Unreadable: s.Unreadable, Totals: s.Totals, ClassificationSummary: s.ClassificationSummary}
	end := pos + limit
	if end > len(s.Rows) {
		end = len(s.Rows)
	}
	for i := pos; i < end; i++ {
		candidate := append(append([]Row(nil), p.Rows...), s.Rows[i])
		probe := p
		probe.Rows = candidate
		next := pos + len(candidate)
		probe.HasMore = next < len(s.Rows)
		probe.NextCursor = nil
		if probe.HasMore {
			value := EncodeCursor(s.ScanID, next)
			probe.NextCursor = &value
		}
		b, _ := json.Marshal(probe)
		if len(b) > ResponseBudget {
			if len(p.Rows) == 0 {
				p.TooLarge = &TooLarge{Bytes: len(b), Budget: ResponseBudget}
				next := pos + 1
				p.HasMore = next < len(s.Rows)
				if p.HasMore {
					value := EncodeCursor(s.ScanID, next)
					p.NextCursor = &value
				}
				return p, nil
			}
			break
		}
		p = probe
	}
	return p, nil
}
