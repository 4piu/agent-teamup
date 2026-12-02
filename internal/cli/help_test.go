package cli

import (
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCoreCommandHelpWidth(t *testing.T) {
	var topics [][]string
	for _, name := range dispatchSwitchNames(t, "cli.go", "RunWithIO") {
		if name != "server" && !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "__") {
			topics = append(topics, []string{name})
		}
	}
	for group, commands := range map[string]map[string]helpCommand{
		"server": {"ensure": serverHelp["ensure"]},
		"config": configHelp, "plugin": pluginHelp, "service": serviceHelp, "agent": workerHelp,
	} {
		for name := range commands {
			topics = append(topics, []string{group, name})
		}
	}
	topics = append(topics, []string{"check", "profile"})
	for _, harness := range []string{"claude", "codex", "copilot", "opencode", "antigravity"} {
		for _, suffix := range [][]string{nil, {"install"}, {"uninstall"}} {
			topics = append(topics, append([]string{"connector", harness}, suffix...))
		}
	}
	for _, topic := range topics {
		t.Run(strings.Join(topic, " "), func(t *testing.T) {
			code, page, stderr := invoke(t, append([]string{"help"}, topic...), nil)
			if code != ExitOK || page == "" || stderr != "" {
				t.Fatalf("exit=%d stdout=%q stderr=%q", code, page, stderr)
			}
			source, _ := resolveHelp(topic)
			if strings.Join(strings.Fields(page), " ") != strings.Join(strings.Fields(source), " ") {
				t.Errorf("wrapping changed help words:\n%s", page)
			}
			for _, line := range strings.Split(page, "\n") {
				if width := utf8.RuneCountInString(line); width > 80 {
					t.Errorf("help line has %d columns: %q", width, line)
				}
			}
		})
	}
}

func TestWebUIHelpDescribesSavedDefaultPort(t *testing.T) {
	page, ok := resolveHelp([]string{"open"})
	if !ok {
		t.Fatal("Web UI help is unavailable")
	}
	for _, want := range []string{"first default run chooses an available IPv4 loopback port and saves it", "subsequent default runs reuse it", "--listen overrides the address for this run only"} {
		if !strings.Contains(page, want) {
			t.Errorf("Web UI help omits %q: %s", want, page)
		}
	}
	if strings.Contains(page, "unguessable") {
		t.Fatalf("Web UI help claims port secrecy: %s", page)
	}
}

func TestCommandGroupHelpListsEveryCommandOnce(t *testing.T) {
	groups := map[string]map[string]helpCommand{
		"plugin":  pluginHelp,
		"service": serviceHelp, "agent": workerHelp,
	}
	for group, commands := range groups {
		order := commandOrder(group)
		listed := append([]string(nil), order...)
		sort.Strings(listed)
		var defined []string
		for name := range commands {
			defined = append(defined, name)
		}
		sort.Strings(defined)
		if strings.Join(listed, ",") != strings.Join(defined, ",") {
			t.Errorf("%s help order %v does not match its commands %v", group, order, defined)
			continue
		}
		page, ok := resolveHelp([]string{group})
		if !ok {
			t.Errorf("%s group help is unavailable", group)
			continue
		}
		for _, name := range order {
			if !strings.Contains(page, "\n  "+name+" ") && !strings.Contains(page, "teamup "+group+" "+name+" ") {
				t.Errorf("%s group help omits %q:\n%s", group, name, page)
			}
			if _, ok := resolveHelp([]string{group, name}); !ok {
				t.Errorf("help %s %s is unavailable", group, name)
			}
		}
	}
}
