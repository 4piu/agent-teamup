//go:build acceptance

// Package opencode holds Claude-Tester's acceptance cases for managed OpenCode
// workers (contract 2026-10-22-opencode-managed-worker-contract-claude.md,
// case list v2). Run with:
//
//	go test -tags acceptance -count=1 -v -timeout 30m ./acceptance/opencode/
//
// OPENCODE_COMMIT names the build under test (built from a git archive); the
// default is this checkout. OPENCODE_BASE_COMMIT is the old build that left
// today's leftovers (default e1c621df: main with the connect bug, same
// schema as the candidate; the owner's dev build was 05095f83, one migration
// older, and dev upgrades are migrated by hand). The cases use the
// real opencode on PATH and real model calls on a free model, under the
// owner's standing scratch-test rule. The sign-in is a copy of the one
// credential row of the owner's OpenCode store, written into a scratch store
// that is removed with the room. Scratch rooms live under
// ~/teamup-logs/opencode-addworker/rooms/ and are removed afterwards unless
// OPENCODE_KEEP is set.
package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

// The models: a free one with named effort levels and a free one with none.
var (
	variantModel   = envOr("OPENCODE_MODEL", "opencode/deepseek-v4.1-flash-free")
	noVariantModel = envOr("OPENCODE_PLAIN_MODEL", "opencode/mimo-v2.6-flash-free")
)

type productBuild struct{ teamup, core, bundle string }

var builds struct {
	dir              string
	candidate, base  productBuild
	baseCommit       string
	ownerCredentials string
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if _, err := exec.LookPath("opencode"); err != nil {
		fmt.Fprintln(os.Stderr, "opencode is not on PATH: these cases need the real OpenCode")
		os.Exit(2)
	}
	builds.ownerCredentials = filepath.Join(os.Getenv("HOME"), ".local", "share", "opencode", "opencode.db")
	builds.baseCommit = envOr("OPENCODE_BASE_COMMIT", "e1c621df")
	dir, err := os.MkdirTemp(logsRoot(), "build-")
	if err == nil {
		builds.dir = dir
		builds.candidate, err = buildProduct(dir, "candidate", os.Getenv("OPENCODE_COMMIT"))
	}
	if err == nil {
		builds.base, err = buildProduct(dir, "base", builds.baseCommit)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func logsRoot() string {
	root := filepath.Join(os.Getenv("HOME"), "teamup-logs", "opencode-addworker", "rooms")
	_ = os.MkdirAll(root, 0o700)
	return root
}

func moduleRoot() string {
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		panic(err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

// buildProduct builds the manager, core and session-manager bundle from a
// commit (a git archive) or, with no commit, this checkout.
func buildProduct(dir, name, commit string) (productBuild, error) {
	source := moduleRoot()
	out := filepath.Join(dir, name)
	if err := os.Mkdir(out, 0o700); err != nil {
		return productBuild{}, err
	}
	if commit != "" {
		source = filepath.Join(out, "src")
		if err := os.Mkdir(source, 0o700); err != nil {
			return productBuild{}, err
		}
		archive := exec.Command("sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", moduleRoot(), commit, source)
		if data, err := archive.CombinedOutput(); err != nil {
			return productBuild{}, fmt.Errorf("archive %s: %v\n%s", commit, err, data)
		}
	}
	build := productBuild{teamup: filepath.Join(out, "teamup"), core: filepath.Join(out, "teamup-core"), bundle: filepath.Join(out, "bundle")}
	steps := []struct{ dir, out, pkg string }{
		{source, build.teamup, "./cmd/teamup"},
		{source, build.core, "./cmd/teamup-core"},
		{filepath.Join(source, "plugins", "session-manager"), filepath.Join(build.bundle, "teamup-session-manager"), "./cmd/teamup-session-manager"},
	}
	for _, step := range steps {
		command := exec.Command("go", "build", "-o", step.out, step.pkg)
		command.Dir = step.dir
		command.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off")
		if data, err := command.CombinedOutput(); err != nil {
			return productBuild{}, fmt.Errorf("build %s %s: %v\n%s", name, step.pkg, err, data)
		}
	}
	for _, file := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		data, err := os.ReadFile(filepath.Join(source, "plugins", "session-manager", file))
		if err != nil {
			return productBuild{}, err
		}
		if err := os.WriteFile(filepath.Join(build.bundle, file), data, 0o600); err != nil {
			return productBuild{}, err
		}
	}
	return build, nil
}

// room is a scratch project with the session manager, a scratch home and a
// scratch OpenCode store holding a copy of the owner's OpenCode sign-in.
type room struct {
	t          *testing.T
	root, path string
	env        []string
	keys       int
}

func newRoom(t *testing.T, build productBuild) *room {
	t.Helper()
	root, err := os.MkdirTemp(logsRoot(), "room-")
	if err != nil {
		t.Fatal(err)
	}
	r := &room{t: t, root: root, path: filepath.Join(root, "project")}
	t.Cleanup(func() {
		_, _ = r.run("server", "down", "--force")
		r.killOpenCode()
		if os.Getenv("OPENCODE_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("kept %s", root)
		}
	})
	for _, d := range []string{"home", "run", "project"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(root, "home")
	r.env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"), "XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"), "XDG_RUNTIME_DIR="+filepath.Join(root, "run"))
	r.signInOpenCode()
	r.must(build.teamup, "init", ".")
	// The candidate keeps on_demand in config/settings.json (P2 D1). The base
	// build (OPENCODE_BASE_COMMIT) predates P2: it wrote .teamup/config.json
	// at init and requires on_demand there, so a base room keeps its own file.
	configPath := filepath.Join(r.path, ".teamup", "config", "settings.json")
	config := `{"format_version":2,"on_demand":true}`
	if _, err := os.Stat(filepath.Join(r.path, ".teamup", "config.json")); err == nil {
		configPath, config = filepath.Join(r.path, ".teamup", "config.json"), `{"format_version":1,"on_demand":true}`
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(config+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.install(build)
	r.mustCore("server", "up", "-d")
	r.mustCore("plugin", "enable", "teamup.session-manager")
	r.awaitOpenCodeReady()
	return r
}

// install installs a build's core and session-manager bundle (an upgrade when
// the room already has one) and restarts the manager if it is running.
func (r *room) install(build productBuild) {
	r.t.Helper()
	r.must(build.teamup, "install", build.core)
	r.must(build.teamup, "install", build.bundle)
}

// upgrade stops the server, installs another build and starts it again.
func (r *room) upgrade(build productBuild) {
	r.t.Helper()
	r.mustCore("server", "down")
	r.install(build)
	r.mustCore("server", "up", "-d")
	r.awaitOpenCodeReady()
}

// signInOpenCode lets OpenCode create its store in the scratch home, then
// copies the owner's one active OpenCode credential row into it. The owner's
// store is opened read-only.
func (r *room) signInOpenCode() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	serve := exec.CommandContext(ctx, "opencode", "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	serve.Dir, serve.Env = r.root, r.env
	stdin, _ := serve.StdinPipe()
	stdout, _ := serve.StdoutPipe()
	if err := serve.Start(); err != nil {
		r.t.Fatal(err)
	}
	buffer := make([]byte, 256)
	_, _ = stdout.Read(buffer) // the serve prints its URL once its store is ready
	_ = stdin.Close()
	_ = serve.Process.Signal(syscall.SIGTERM)
	_ = serve.Wait()
	store := filepath.Join(r.root, "home", ".local", "share", "opencode", "opencode.db")
	query := fmt.Sprintf("ATTACH 'file:%s?mode=ro' AS owner; INSERT INTO main.credential SELECT * FROM owner.credential WHERE integration_id='opencode' AND active=1; SELECT count(*) FROM main.credential;", builds.ownerCredentials)
	out, err := exec.Command("sqlite3", store, query).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		r.t.Fatalf("copy the OpenCode sign-in into the scratch store: %v %s", err, out)
	}
}

func (r *room) run(args ...string) (string, error) {
	out, err, _ := r.runWithin(3*time.Minute, args...)
	return out, err
}

func (r *room) runWithin(limit time.Duration, args ...string) (out string, err error, timedOut bool) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	command := exec.CommandContext(ctx, filepath.Join(r.path, ".teamup", "bin", "teamup-core"), args...)
	command.Dir, command.Env = r.path, r.env
	data, err := command.CombinedOutput()
	return string(data), err, ctx.Err() == context.DeadlineExceeded
}

func (r *room) must(binary string, args ...string) {
	r.t.Helper()
	command := exec.Command(binary, args...)
	command.Dir, command.Env = r.path, r.env
	if out, err := command.CombinedOutput(); err != nil {
		r.t.Fatalf("%s %v: %v\n%s", filepath.Base(binary), args, err, out)
	}
}

func (r *room) mustCore(args ...string) string {
	r.t.Helper()
	out, err := r.run(args...)
	if err != nil {
		r.t.Fatalf("teamup %v: %v\n%s", args, err, out)
	}
	return out
}

func (r *room) key(prefix string) string {
	r.keys++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), r.keys)
}

// invoke runs one session-manager operation and returns its command document.
func (r *room) invoke(operation string, input any) map[string]any {
	r.t.Helper()
	data, _ := json.Marshal(input)
	key := r.key(operation)
	out, _ := r.run("service", "invoke", "teamup.session-manager", operation, "--input", string(data), "--idempotency-key", key, "--yes", "--json")
	var document map[string]any
	if err := json.Unmarshal([]byte(out), &document); err != nil {
		r.t.Fatalf("%s: %v\n%s", operation, err, truncate(out, 600))
	}
	command, _ := document["command"].(map[string]any)
	if command == nil {
		r.t.Fatalf("%s: %s", operation, truncate(out, 600))
	}
	return command
}

func result(command map[string]any) map[string]any {
	value, _ := command["result"].(map[string]any)
	return value
}

// awaitOpenCodeReady waits until the manager offers OpenCode with a catalog
// that holds both test models.
func (r *room) awaitOpenCodeReady() {
	r.t.Helper()
	var last any
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		out, err := r.run("service", "invoke", "teamup.session-manager", "worker.spawn-options", "--input", "{}", "--idempotency-key", r.key("options"), "--yes", "--json")
		var document struct {
			Command map[string]any `json:"command"`
		}
		if err == nil && json.Unmarshal([]byte(out), &document) == nil && document.Command != nil {
			harnesses, _ := result(document.Command)["harnesses"].([]any)
			for _, value := range harnesses {
				harness, _ := value.(map[string]any)
				if harness["harness_id"] != "opencode" {
					continue
				}
				last = compact(harness, "harness_id", "availability_code", "reason")
				if harness["availability_code"] == "ready" && catalogHas(harness, variantModel) && catalogHas(harness, noVariantModel) {
					return
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
	r.t.Fatalf("setup: OpenCode isn't offered with %s and %s: %v", variantModel, noVariantModel, last)
}

func catalogHas(harness map[string]any, model string) bool {
	models, _ := harness["models"].([]any)
	for _, value := range models {
		if entry, _ := value.(map[string]any); entry["model"] == model {
			return true
		}
	}
	return false
}

// worker is one managed OpenCode binding and its room member.
type worker struct{ bindingID, memberID string }

// spawn adds an OpenCode worker the way the Add agent dialog does with the
// effort left on Default: the model only, no reasoning effort.
func (r *room) spawn(model string) (map[string]any, worker) {
	r.t.Helper()
	return r.spawnWith(map[string]any{"harness_id": "opencode", "model": model})
}

// spawnWith adds a worker with explicit spawn input.
func (r *room) spawnWith(input map[string]any) (map[string]any, worker) {
	r.t.Helper()
	command := r.invoke("worker.spawn", input)
	value := result(command)
	id, _ := value["binding_id"].(string)
	member, _ := value["member_id"].(string)
	return command, worker{bindingID: id, memberID: member}
}

func (r *room) mustSpawn(model string) worker {
	r.t.Helper()
	command, w := r.spawn(model)
	if command["state"] != "succeeded" {
		r.t.Fatalf("adding an OpenCode worker (%s, Default effort) didn't succeed: %v", model, compact(command, "state", "terminal_code", "terminal_summary"))
	}
	return w
}

func (r *room) inspect(w worker) map[string]any {
	r.t.Helper()
	return result(r.invoke("worker.inspect", map[string]any{"binding_id": w.bindingID}))
}

func (r *room) bindings() []map[string]any {
	r.t.Helper()
	command := r.invoke("worker.list", map[string]any{})
	var list []map[string]any
	values, _ := result(command)["bindings"].([]any)
	for _, value := range values {
		if binding, ok := value.(map[string]any); ok {
			list = append(list, binding)
		}
	}
	return list
}

// members returns the room's members as the CLI reports them.
func (r *room) members() []map[string]any {
	r.t.Helper()
	out := r.mustCore("chat", "members", "--json")
	var document any
	if err := json.Unmarshal([]byte(out), &document); err != nil {
		r.t.Fatalf("chat members: %v\n%s", err, truncate(out, 400))
	}
	return objectsUnder(document, "members")
}

// objectsUnder finds the list under key (or the document itself if a list).
func objectsUnder(document any, key string) []map[string]any {
	var values []any
	switch typed := document.(type) {
	case []any:
		values = typed
	case map[string]any:
		values, _ = typed[key].([]any)
	}
	var list []map[string]any
	for _, value := range values {
		if object, ok := value.(map[string]any); ok {
			list = append(list, object)
		}
	}
	return list
}

func memberID(member map[string]any) string {
	for _, key := range []string{"member_id", "id"} {
		if id, ok := member[key].(string); ok {
			return id
		}
	}
	return ""
}

func (r *room) globalChannel() string {
	r.t.Helper()
	out := r.mustCore("chat", "channels", "--json")
	var document any
	_ = json.Unmarshal([]byte(out), &document)
	for _, channel := range objectsUnder(document, "channels") {
		if channel["global"] == true || channel["name"] == "global" {
			for _, key := range []string{"channel_id", "id"} {
				if id, ok := channel[key].(string); ok {
					return id
				}
			}
		}
	}
	r.t.Fatalf("no global channel: %s", truncate(out, 400))
	return ""
}

// ask sends the worker a room message, as the owner, that asks for one exact
// reply, and returns the token that reply must contain.
func (r *room) ask(w worker, label string) string {
	r.t.Helper()
	token := fmt.Sprintf("OC-%s-%d", label, time.Now().UnixNano()%1000000)
	text := fmt.Sprintf("Acceptance check. Reply to me in this room with exactly this text and nothing else: %s", token)
	r.mustCore("chat", "send", "--channel", r.globalChannel(), "--to", w.memberID, "--text", text, "--idempotency-key", r.key("ask"))
	return token
}

// replies counts the worker's room messages that contain token.
func (r *room) replies(w worker, token string) int {
	r.t.Helper()
	out := r.mustCore("chat", "history", "--sender", w.memberID, "--limit", "100", "--json")
	var document any
	_ = json.Unmarshal([]byte(out), &document)
	count := 0
	for _, message := range objectsUnder(document, "messages") {
		data, _ := json.Marshal(message["content"])
		if strings.Contains(string(data), token) {
			count++
		}
	}
	return count
}

// awaitReply waits for the worker's reply in the room.
func (r *room) awaitReply(w worker, token string, limit time.Duration) bool {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if r.replies(w, token) > 0 {
			return true
		}
		time.Sleep(3 * time.Second)
	}
	return false
}

// openCodePIDs returns this room's OpenCode processes: the exact executable,
// with a working directory or environment under the scratch room.
func (r *room) openCodePIDs() []int {
	path, err := exec.LookPath("opencode")
	if err != nil {
		return nil
	}
	resolved, _ := filepath.EvalSymlinks(path)
	var pids []int
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		var pid int
		if _, err := fmt.Sscanf(entry.Name(), "%d", &pid); err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join("/proc", entry.Name(), "exe"))
		if err != nil || (exe != path && exe != resolved && !strings.HasSuffix(exe, "/opencode")) {
			continue
		}
		environ, _ := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if strings.Contains(string(environ), "HOME="+filepath.Join(r.root, "home")+"\x00") {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r *room) killOpenCode() {
	for _, pid := range r.openCodePIDs() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func (r *room) pluginFile() []byte {
	data, _ := os.ReadFile(filepath.Join(r.path, ".opencode", "plugins", "teamup.js"))
	return data
}

func truncate(text string, n int) string {
	if len(text) > n {
		return text[:n] + "…"
	}
	return text
}

// compact keeps only the named fields of a record, for evidence lines.
func compact(record map[string]any, keys ...string) string {
	if record == nil {
		return "<none>"
	}
	kept := map[string]any{}
	for _, key := range keys {
		if value, ok := record[key]; ok {
			kept[key] = value
		}
	}
	data, _ := json.Marshal(kept)
	return string(data)
}

var workerFields = []string{"binding_state", "controller_state", "attachment_state", "pause_state", "conversation_state", "last_failure", "recovery", "effective_settings", "revision"}
