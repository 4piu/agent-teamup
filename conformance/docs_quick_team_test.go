//go:build linux

package conformance

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type docsDiagnostics struct {
	Outcome string `json:"outcome"`
	Project struct {
		Detected  bool   `json:"detected"`
		ProjectID string `json:"project_id"`
	} `json:"project"`
	Connectors []struct {
		AdapterID    string `json:"adapter_id"`
		InstallState string `json:"install_state"`
	} `json:"connectors"`
}

type docsMembers struct {
	Members []struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	} `json:"members"`
}

type docsChannels struct {
	Channels []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Global bool   `json:"global"`
	} `json:"channels"`
}

type docsHistory struct {
	Messages []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"messages"`
}

type docsStatus struct {
	State    string `json:"state"`
	PID      int    `json:"pid"`
	OnDemand bool   `json:"on_demand"`
}

func TestR8QuickTeamAndRecoveryDocsInCleanRootlessHome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping clean-user documentation workflow")
	}
	if os.Geteuid() == 0 {
		t.Skip("the release documentation gate must run as an unprivileged user")
	}

	repository := gitOutput(t, "rev-parse", "--show-toplevel")
	assertDocumentedCommands(t, repository)

	root, err := os.MkdirTemp("/tmp", "tu-r8-docs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove documentation test scratch: %v", err)
		}
	})
	cacheOutput, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("resolve shared Go test caches: %v", err)
	}
	caches := strings.Split(strings.TrimSpace(string(cacheOutput)), "\n")
	if len(caches) != 2 || caches[0] == "" || caches[1] == "" {
		t.Fatalf("invalid Go cache paths: %q", cacheOutput)
	}
	home := filepath.Join(root, "home")
	binDirectory := filepath.Join(home, ".local", "bin")
	config := filepath.Join(root, "config")
	data := filepath.Join(root, "data")
	state := filepath.Join(root, "state")
	cache := filepath.Join(root, "cache")
	runtimeDirectory := filepath.Join(root, "runtime")
	temporary := filepath.Join(root, "tmp")
	project := filepath.Join(root, "project")
	for _, directory := range []string{home, binDirectory, config, data, state, cache, runtimeDirectory, temporary, project} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	target := filepath.Join(binDirectory, "teamup")
	bootstrap := filepath.Join(binDirectory, "teamup-core")
	for path, pkg := range map[string]string{target: "./cmd/teamup", bootstrap: "./cmd/teamup-core"} {
		build := exec.Command("go", "build", "-o", path, pkg)
		build.Dir = repository
		build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build rootless documentation binary %s: %v\n%s", pkg, err, output)
		}
	}

	// Connector installation only needs to resolve the harness path. Existing
	// live connector tests own native behavior; this gate owns the clean-user
	// setup and recovery commands documented for the base executable.
	fakeCodex := filepath.Join(binDirectory, "codex")
	if err := os.WriteFile(fakeCodex, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	environment := releaseEnvironment(os.Environ(),
		// Keep build caches outside the disposable application home.
		"GOMODCACHE="+caches[0],
		"GOCACHE="+caches[1],
		"HOME="+home,
		"PATH="+binDirectory+":"+os.Getenv("PATH"),
		"TMPDIR="+temporary,
		"XDG_CACHE_HOME="+cache,
		"XDG_CONFIG_HOME="+config,
		"XDG_DATA_HOME="+data,
		"XDG_STATE_HOME="+state,
		"XDG_RUNTIME_DIR="+runtimeDirectory,
		"CODEX_HOME="+filepath.Join(home, ".codex"),
		"TEAMUP_ENABLE_TEST_COMMANDS=",
	)
	t.Cleanup(func() {
		_, _ = releaseCommand(target, project, environment, "server", "down", "--force")
	})

	runReleaseCommand(t, target, project, environment, "init", ".")
	runReleaseCommand(t, target, project, environment, "install", bootstrap)
	runReleaseCommand(t, target, project, environment, "config", "set", "on_demand", "true")
	dryRun := runReleaseCommand(t, target, project, environment, "connector", "codex", "install", "--dry-run")
	if !bytes.Contains(dryRun, []byte("Dry run only")) {
		t.Fatalf("connector dry run was not explicit:\n%s", dryRun)
	}
	runReleaseCommand(t, target, project, environment, "connector", "codex", "install")

	diagnostics := decodeDocsJSON[docsDiagnostics](t,
		runReleaseCommand(t, target, project, environment, "diagnostics", "--json"))
	if diagnostics.Outcome != "succeeded" || !diagnostics.Project.Detected || diagnostics.Project.ProjectID == "" {
		t.Fatalf("incomplete diagnostics: %#v", diagnostics)
	}
	foundCodex := false
	for _, connector := range diagnostics.Connectors {
		if connector.AdapterID == "teamup.codex" {
			foundCodex = connector.InstallState == "installed"
		}
	}
	if !foundCodex {
		t.Fatalf("diagnostics did not confirm Codex setup: %#v", diagnostics.Connectors)
	}

	started := decodeDocsJSON[docsStatus](t,
		runReleaseCommand(t, target, project, environment, "server", "ensure", "--json"))
	if started.PID <= 0 || !started.OnDemand || started.State == "not_running" {
		t.Fatalf("on-demand ensure did not start one server: %#v", started)
	}

	members := decodeDocsJSON[docsMembers](t,
		runReleaseCommand(t, target, project, environment, "chat", "members", "--json"))
	channels := decodeDocsJSON[docsChannels](t,
		runReleaseCommand(t, target, project, environment, "chat", "channels", "--json"))
	ownerID, channelID := "", ""
	for _, member := range members.Members {
		if member.Kind == "human" {
			ownerID = member.ID
		}
	}
	for _, channel := range channels.Channels {
		if channel.Global && channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if ownerID == "" || channelID == "" {
		t.Fatalf("zero-config room missing owner/global channel: members=%#v channels=%#v", members, channels)
	}

	const durableText = "clean-user documentation recovery marker"
	runReleaseCommand(t, target, project, environment, "chat", "send", "--json",
		"--channel", channelID, "--to", ownerID, "--text", durableText)
	assertDocsHistoryContains(t, target, project, environment, durableText)

	runReleaseCommand(t, target, project, environment, "server", "down")
	stopped := decodeDocsJSON[docsStatus](t,
		runReleaseCommand(t, target, project, environment, "server", "status", "--json"))
	if stopped.State != "not_running" || !stopped.OnDemand {
		t.Fatalf("down changed the on-demand preference or stayed running: %#v", stopped)
	}
	runReleaseCommand(t, target, project, environment, "server", "ensure")
	assertDocsHistoryContains(t, target, project, environment, durableText)

	database := filepath.Join(project, ".teamup", "data", "room.sqlite3")
	if info, err := os.Stat(database); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("project-local room database is unavailable: info=%v err=%v", info, err)
	}
}

func assertDocumentedCommands(t *testing.T, repository string) {
	t.Helper()
	checks := map[string][]string{
		"docs/quick-team.md": {
			"teamup install --from", "teamup server up -d",
			"teamup connector codex install --dry-run", "teamup connector copilot install --dry-run",
			"teamup connector opencode install --dry-run",
			"teamup chat members", "teamup chat channels", "teamup chat send", "teamup chat watch",
		},
		"docs/recovery.md": {
			"teamup diagnostics", "teamup server status --json", "teamup server ensure",
			"teamup server down --force", "There is no automatic migration",
			".teamup/data/room.sqlite3",
		},
		"docs/plugins.md": {
			"teamup install --from <checkout> --plugin session-manager", "teamup install --from <checkout> --plugin webui",
			"teamup webui", "teamup enable teamup.session-manager",
			"teamup service operations teamup.session-manager",
			"teamup enable teamup.discord-bridge", "teamup server up -d",
			"teamup plugin remove teamup.session-manager",
		},
		"docs/development.md": {
			"go run ./cmd/teamup self-update --from", "teamup install --from",
			"teamup install --from <checkout> --plugin session-manager",
		},
	}
	for relative, required := range checks {
		data, err := os.ReadFile(filepath.Join(repository, relative))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("scripts/dev.sh")) || bytes.Contains(data, []byte("scripts/install.sh")) {
			t.Errorf("%s still documents a removed development script", relative)
		}
		for _, value := range required {
			if !bytes.Contains(data, []byte(value)) {
				t.Errorf("%s does not contain tested command fragment %q", relative, value)
			}
		}
	}
	readme, err := os.ReadFile(filepath.Join(repository, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(readme, []byte("scripts/dev.sh")) || !bytes.Contains(readme, []byte("teamup install --from")) {
		t.Error("README.md does not describe only the teamup install --from flow")
	}
	if !bytes.Contains(readme, []byte("docs/plugins.md")) {
		t.Error("README.md does not link the optional plugins guide")
	}
}

func assertDocsHistoryContains(t *testing.T, executable, project string, environment []string, text string) {
	t.Helper()
	history := decodeDocsJSON[docsHistory](t,
		runReleaseCommand(t, executable, project, environment, "chat", "history", "--json"))
	for _, message := range history.Messages {
		if message.Content.Text == text {
			return
		}
	}
	t.Fatalf("durable history does not contain %q: %#v", text, history.Messages)
}

func decodeDocsJSON[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, data)
	}
	return value
}
