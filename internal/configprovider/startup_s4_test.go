package configprovider

import (
	"strings"
	"testing"
)

func TestStartupWarningsKeepValidSettingsAndReloadAtomic(t *testing.T) {
	root := newRoot(t)
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":300,"agents_after_server_restart":"on"}`)
	p, problems := Open(root, Options{})
	if p == nil || len(problems) > 0 {
		t.Fatalf("warn-class start refused: %v", problems)
	}
	if p.Current().Room.ExcerptBytes != 300 {
		t.Fatal("valid setting lost with retired key")
	}
	before := p.Current().Revision
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":400,"bogus":1}`)
	result := p.Reload()
	if result.Applied || p.Current().Revision != before || p.Running().Room.ExcerptBytes != 300 {
		t.Fatal("refused reload changed running state")
	}
	put(t, root, "settings.json", `{"format_version":2,"excerpt_bytes":400}`)
	if result = p.Reload(); !result.Applied || p.Running().Room.ExcerptBytes != 400 {
		t.Fatalf("fixed reload: %+v", result)
	}
}

func TestStartupMalformedSettingsStillRefuses(t *testing.T) {
	root := newRoot(t)
	put(t, root, "settings.json", `{"format_version":`)
	p, problems := Open(root, Options{})
	if p != nil || len(problems) == 0 || !strings.HasPrefix(problems[0].String(), "settings.json:") {
		t.Fatalf("malformed settings accepted: %v", problems)
	}
}
