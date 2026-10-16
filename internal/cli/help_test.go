package cli

import (
	"sort"
	"strings"
	"testing"
)

func TestWebUIHelpDescribesSavedDefaultPort(t *testing.T) {
	page, ok := resolveHelp([]string{"webui"})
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
		"server": serverHelp, "chat": chatHelp, "plugin": pluginHelp,
		"service": serviceHelp, "worker": workerHelp,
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
