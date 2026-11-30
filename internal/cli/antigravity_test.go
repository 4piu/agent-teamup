package cli

import (
	"bytes"
	"strings"
	"testing"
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
			if code != ExitUsage || out.Len() != 0 || !strings.Contains(errs.String(), "Managed Antigravity needs the host's launch environment.") {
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
	root, managed, err := ManagedConnectorProject([]string{"connector", "antigravity", "mcp", "--managed", "--project", "/p"})
	if err != nil || !managed || root != "/p" {
		t.Fatalf("root=%q managed=%v err=%v", root, managed, err)
	}
	if _, managed, _ = ManagedConnectorProject([]string{"connector", "antigravity", "mcp", "--project", "/p"}); managed {
		t.Fatal("a route without --managed was managed")
	}
}
