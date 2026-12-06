package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// AG-3 / U-16: the managed route needs the host's complete launch variables.
func TestManagedAntigravityRequiresCompleteLaunchEnvironment(t *testing.T) {
	const member, uuid = "mem_zvgx9grn9nn3xmggh61qp50dzg", "7feb2913-9f4c-49f3-a328-1a8f1dc67fbd"
	for _, tc := range []struct{ name, link, member, nonce, subject string }{
		{name: "absent"},
		{"no member", "/var/tmp/host.sock", "", strings.Repeat("a", 64), "antigravity:" + uuid},
		{"malformed subject", "/var/tmp/host.sock", member, strings.Repeat("a", 64), "antigravity:not-a-uuid"},
		{"another namespace", "/var/tmp/host.sock", member, strings.Repeat("a", 64), "copilot:" + uuid},
		{"relative socket", "host.sock", member, strings.Repeat("a", 64), "antigravity:" + uuid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEAMUP_MANAGED_LINK", tc.link)
			t.Setenv("TEAMUP_MANAGED_MEMBER", tc.member)
			t.Setenv("TEAMUP_MANAGED_NONCE", tc.nonce)
			t.Setenv("TEAMUP_MANAGED_SUBJECT", tc.subject)
			var out, errs bytes.Buffer
			code := runAntigravityConnector([]string{"mcp", "--managed"}, "", strings.NewReader(""), &out, &errs)
			if code != ExitUsage || out.Len() != 0 || !strings.Contains(errs.String(), "Managed Antigravity needs the agent manager's launch environment.") {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errs.String())
			}
		})
	}
}

func TestAntigravityOtherArgumentsGiveTheUsageText(t *testing.T) {
	for _, args := range [][]string{nil, {"mcp", "--managed", "x"}, {"mcp", "x"}, {"hook", "x"}, {"bridge"}} {
		var out, errs bytes.Buffer
		code := runAntigravityConnector(args, "", strings.NewReader(""), &out, &errs)
		if code != ExitUsage || out.Len() != 0 || !strings.Contains(errs.String(), "usage: teamup connector claude|codex|copilot|opencode|antigravity ...") {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out.String(), errs.String())
		}
	}
}

func TestAntigravitySetupArgumentsGiveTheirUsageText(t *testing.T) {
	for _, args := range [][]string{{"install", "x"}, {"uninstall", "--dry-run", "x"}, {"install", "--force"}} {
		var out, errs bytes.Buffer
		code := runAntigravityConnector(args, "", strings.NewReader(""), &out, &errs)
		want := "usage: teamup connector antigravity " + args[0] + " [--dry-run]"
		if code != ExitUsage || out.Len() != 0 || !strings.Contains(errs.String(), want) {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out.String(), errs.String())
		}
	}
}

// AB-5: the hook command prints {} and exits 0 whatever it is given.
func TestAntigravityHookAlwaysPrintsAnEmptyAnswerAndExitsZero(t *testing.T) {
	for _, input := range []string{"", "garbage", `{"hookEventName":"Stop","conversationId":"aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa","cwd":"/nowhere/at/all"}`} {
		var out, errs bytes.Buffer
		code := runAntigravityConnector([]string{"hook"}, "", strings.NewReader(input), &out, &errs)
		if code != ExitOK || strings.TrimSpace(out.String()) != "{}" || errs.Len() != 0 {
			t.Fatalf("%q: code=%d out=%q err=%q", input, code, out.String(), errs.String())
		}
	}
}

func TestManagedConnectorProjectAcceptsAntigravity(t *testing.T) {
	project := t.TempDir()
	root, managed, err := ManagedConnectorProject([]string{"connector", "antigravity", "mcp", "--managed", "--project", project})
	if err != nil || !managed || root != project {
		t.Fatalf("root=%q managed=%v err=%v", root, managed, err)
	}
	if _, managed, _ = ManagedConnectorProject([]string{"connector", "antigravity", "mcp", "--project", project}); managed {
		t.Fatal("a route without --managed was managed")
	}
}

// cli.md §8 / AB-18 / AB-19: output lines, notes and the kept rule.
func TestAntigravityInstallAndUninstallOutput(t *testing.T) {
	root, _ := inProject(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	bin := t.TempDir()
	launcher := filepath.Join(bin, toolchain.ProgramName("teamup"))
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEAMUP_MANAGER_EXECUTABLE", launcher)
	run := func(args ...string) (string, int, string) {
		var out, diagnostic bytes.Buffer
		code := Run(append([]string{"connector", "antigravity"}, args...), os.Getenv, &out, &diagnostic)
		return out.String(), code, diagnostic.String()
	}
	mcp, hooks, rule := filepath.Join(root, ".agents", "mcp_config.json"), filepath.Join(root, ".agents", "hooks.json"), filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	out, code, errs := run("install", "--dry-run")
	want := "change: " + mcp + "\nchange: " + hooks + "\nchange: " + rule + "\nDry run only; no files were changed.\n"
	if code != ExitOK || out != want {
		t.Fatalf("dry run: code=%d out=%q err=%q", code, out, errs)
	}
	if _, err := os.Stat(mcp); !os.IsNotExist(err) {
		t.Fatal("a dry run wrote a file")
	}
	out, code, errs = run("install")
	if code != ExitOK || !strings.Contains(out, "Antigravity connection installed for project ") || !strings.Contains(out, "(3 project file changes).\n") ||
		!strings.Contains(out, "Antigravity loads Teamup's server and hooks from this project's .agents folder; restart any Antigravity session already running here.\n") ||
		!strings.Contains(out, "At its next start here Antigravity asks \"Do you trust the contents of this project?\"; choose \"Yes, I trust this folder\", or Teamup's server and hooks don't load.\n") ||
		!strings.HasSuffix(out, "Setup files point to "+launcher+".\n") {
		t.Fatalf("install: code=%d out=%q err=%q", code, out, errs)
	}
	out, code, _ = run("install")
	if code != ExitOK || strings.Contains(out, "change: ") || !strings.Contains(out, "(0 project file changes)") {
		t.Fatalf("second install: out=%q", out)
	}
	out, code, errs = run("uninstall")
	if code != ExitOK || !strings.Contains(out, "Kept mcp(teamup/*) in "+rule+"; it covers every project's Teamup server.\n") ||
		!strings.Contains(out, "Antigravity connection removed for project ") || !strings.Contains(out, "(2 project file changes).\n") {
		t.Fatalf("uninstall: code=%d out=%q err=%q", code, out, errs)
	}
	// A foreign entry is refused with its text and exit 1, nothing written.
	if err := os.WriteFile(mcp, []byte(`{"mcpServers":{"teamup":{"command":"other"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code, errs = run("install")
	if code != ExitFailure || out != "" || !strings.HasPrefix(errs, "teamup: prepare Antigravity connector: conflicting Teamup Antigravity server already exists in "+mcp) {
		t.Fatalf("foreign entry: code=%d out=%q err=%q", code, out, errs)
	}
}
