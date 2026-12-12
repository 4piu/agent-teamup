//go:build acceptance

package p2config

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// A tester-owned fixture service, installed through the normal plugin install
// and enabled, holds a real service session. It writes every service context
// and every frame it receives to a ledger file; the test reads that ledger.
// Bundle id "teamup.session-manager" makes the same fixture the host that
// receives the templates section; "fixture.configuration" receives only its own section.
// No model, native app or real session manager is involved.

const sessionManagerID = "teamup.session-manager"

type serviceFixture struct {
	f        *fixture
	pluginID string
	dir      string
}

func (f *fixture) repoRoot() string {
	out, err := exec.Command("git", "-C", ".", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		f.t.Fatalf("locate repository root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) goBuild(output, target string, tags ...string) {
	f.t.Helper()
	args := []string{"build"}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	args = append(args, "-o", output, target)
	cmd := exec.Command("go", args...)
	cmd.Dir = f.repoRoot()
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("build %s: %v\n%s", target, err, out)
	}
}

// installService builds the fixture bundle for pluginID, installs it through
// the entry's public install, and enables it. Call after resetConfig and
// before up: the bundle's config-defaults become config/plugin.<short>.json.
func (f *fixture) installService(pluginID string) *serviceFixture {
	f.t.Helper()
	sf := &serviceFixture{f: f, pluginID: pluginID, dir: filepath.Join(f.root, "service-"+pluginID)}
	bundle := filepath.Join(sf.dir, "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "config-defaults"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	state := filepath.Join(sf.dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		f.t.Fatal(err)
	}
	const fixturePackage = "./acceptance/room-configuration/fixture-service"
	f.goBuild(filepath.Join(bundle, "teamup-config-fixture-service"), fixturePackage, "acceptance")
	repo := f.repoRoot()
	manifestBytes, err := os.ReadFile(filepath.Join(repo, fixturePackage, "manifest.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		f.t.Fatal(err)
	}
	manifest["plugin_id"] = pluginID
	if pluginID == sessionManagerID {
		const templatesSchema = "schemas/templates.schema.json"
		schema, err := os.ReadFile(filepath.Join(repo, "plugins/session-manager", templatesSchema))
		if err != nil {
			f.t.Fatal(err)
		}
		schemaPath := filepath.Join(bundle, templatesSchema)
		if err := os.MkdirAll(filepath.Dir(schemaPath), 0o700); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(schemaPath, schema, 0o600); err != nil {
			f.t.Fatal(err)
		}
		manifest["config_schemas"] = map[string]string{"templates.json": templatesSchema}
	}
	manifestBytes, err = json.Marshal(manifest)
	if err != nil {
		f.t.Fatal(err)
	}
	defaults, _ := json.Marshal(map[string]any{"state_dir": state})
	for name, data := range map[string][]byte{"manifest.json": manifestBytes, "THIRD_PARTY_NOTICES.txt": []byte("Test fixture has no third-party dependencies.\n"), "config-defaults/settings.json": defaults} {
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	manager := filepath.Join(f.root, "teamup-entry")
	if _, err := os.Lstat(manager); err != nil {
		f.goBuild(manager, "./cmd/teamup")
	}
	install := exec.Command(manager, "install", bundle)
	install.Dir, install.Env = f.project, f.env
	if out, err := install.CombinedOutput(); err != nil {
		f.t.Fatalf("fixture precondition: install service bundle: %v\n%s", err, out)
	}
	if !f.configExists("plugin." + strings.TrimPrefix(pluginID, "teamup.") + ".json") {
		f.t.Fatalf("fixture precondition: install did not write config/plugin.%s.json", strings.TrimPrefix(pluginID, "teamup."))
	}
	return sf
}

// enable starts the service and waits for its first service context.
func (sf *serviceFixture) enable() {
	sf.f.t.Helper()
	sf.f.must("plugin", "enable", sf.pluginID, "--json")
	sf.f.waitFor(actionTimeout, func() bool { return len(sf.entries("context")) >= 1 }, "service context in the fixture ledger")
}

type ledgerEntry struct {
	Kind  string          `json:"kind"`
	Event string          `json:"event"`
	Data  string          `json:"data"`
	Body  json.RawMessage `json:"body"`
}

func (sf *serviceFixture) all() []ledgerEntry {
	file, err := os.Open(filepath.Join(sf.dir, "state", "ledger.jsonl"))
	if err != nil {
		return nil
	}
	defer file.Close()
	var entries []ledgerEntry
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for scanner.Scan() {
		var e ledgerEntry
		if json.Unmarshal(scanner.Bytes(), &e) == nil {
			entries = append(entries, e)
		}
	}
	return entries
}

func (sf *serviceFixture) entries(kind string) []ledgerEntry {
	var out []ledgerEntry
	for _, e := range sf.all() {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// serviceID is the service this fixture runs as, from its service context.
func (sf *serviceFixture) serviceID() string {
	for _, e := range sf.entries("context") {
		var ctx struct {
			ServiceID string `json:"service_id"`
		}
		if json.Unmarshal(e.Body, &ctx) == nil && ctx.ServiceID != "" {
			return ctx.ServiceID
		}
	}
	return ""
}

type durableFrame struct {
	EventType       string `json:"event_type"`
	TargetServiceID string `json:"target_service_id"`
}

// configChanged returns the config.changed frames on the service's own stream
// that are addressed to this service: event_type config.changed with
// target_service_id equal to its own ID. Room-wide frames and frames addressed
// to another service are never counted here; see otherConfigChanged.
func (sf *serviceFixture) configChanged() []ledgerEntry {
	own := sf.serviceID()
	var out []ledgerEntry
	for _, e := range sf.entries("frame") {
		var d durableFrame
		if e.Event == "durable.event" && json.Unmarshal([]byte(e.Data), &d) == nil && d.EventType == "config.changed" && own != "" && d.TargetServiceID == own {
			out = append(out, e)
		}
	}
	return out
}

// otherConfigChanged returns config.changed frames not addressed to this
// service (room-wide, or another target), logged separately and not counted.
func (sf *serviceFixture) otherConfigChanged() []ledgerEntry {
	own := sf.serviceID()
	var out []ledgerEntry
	for _, e := range sf.entries("frame") {
		var d durableFrame
		if e.Event == "durable.event" && json.Unmarshal([]byte(e.Data), &d) == nil && d.EventType == "config.changed" && d.TargetServiceID != own {
			out = append(out, e)
		}
	}
	return out
}

// section returns the named section of the latest service context.
func (sf *serviceFixture) section(name string) string {
	contexts := sf.entries("context")
	if len(contexts) == 0 {
		return ""
	}
	var ctx struct {
		Config struct {
			Sections map[string]json.RawMessage `json:"sections"`
		} `json:"config"`
	}
	if json.Unmarshal(contexts[len(contexts)-1].Body, &ctx) != nil {
		return ""
	}
	return string(ctx.Config.Sections[name])
}

// expectAddressed waits for exactly want addressed copies since base, holds
// for hold, then fails with the raw frames if the count differs. Ignored
// frames (anything that is not config.changed) are reported, not counted.
func (sf *serviceFixture) expectAddressed(base, want int, hold time.Duration) {
	sf.f.t.Helper()
	if want > 0 {
		sf.f.waitFor(actionTimeout, func() bool { return len(sf.configChanged()) >= base+want }, "config.changed addressed to the service on its stream")
	}
	time.Sleep(hold)
	got := sf.configChanged()
	if len(got)-base != want {
		var raw []string
		for _, e := range got {
			raw = append(raw, e.Data)
		}
		var other []string
		for _, e := range sf.otherConfigChanged() {
			other = append(other, e.Data)
		}
		sf.f.t.Fatalf("service received %d config.changed frames addressed to itself, want %d\naddressed frames: %v\nroom-wide or other-target config.changed frames (not counted): %v", len(got)-base, want, raw, other)
	}
}
