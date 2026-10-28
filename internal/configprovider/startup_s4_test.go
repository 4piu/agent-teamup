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

func TestStartupDefectiveDismissedMemberFileIsRemoved(t *testing.T) {
	root := newRoot(t)
	id := "mem_00000000000000000000000000"
	put(t, root, "members/"+id+".json", `{`)
	p, ps := Open(root, Options{})
	if p == nil || len(ps) != 0 {
		t.Fatalf("startup refused: %v", ps)
	}
	p.SetMemberState(func(string) (MemberState, error) { return MemberDismissed, nil })
	repaired := p.ApplyMemberState()
	if len(repaired) != 1 || !strings.Contains(repaired[0], "removed (member was removed).") {
		t.Fatalf("defective dismissed file not repaired: %v", repaired)
	}
	if len(p.Current().Problems) != 0 {
		t.Fatalf("repaired file warning persisted: %v", p.Current().Problems)
	}
}

func TestRemovedKeysKeepExactMessages(t *testing.T) {
	reasons := map[string]string{
		"wake_reminder_interval_ms":   "was removed; there is no periodic reminder wake any more; delete the key",
		"wake_coalesce_ms":            "was removed; replaced by normal_delay_ms, amend_ms and max_amendments",
		"low_wake_after_ms":           "was removed; replaced by low_delay_ms (-1 means never)",
		"watch_inline_observation_ms": "was removed; nothing used this setting; delete the key",
		"watch_decision_deadline_ms":  "was removed; nothing used this setting; delete the key",
		"jobs_running_per_owner":      "was removed; nothing used this setting; delete the key",
		"jobs_running_per_room":       "was removed; nothing used this setting; delete the key",
		"notice_budget_per_owner":     "was removed; nothing used this setting; delete the key",
		"job_retention_hours":         "was removed; nothing used this setting; delete the key",
		"recovery_backoff_min_ms":     "was removed; nothing used this setting; delete the key",
		"recovery_backoff_max_ms":     "was removed; nothing used this setting; delete the key",
		"operation_queue_capacity":    "was removed; nothing used this setting; delete the key",
		"agents_after_server_restart": "retired; it is now restart_policy.default in plugins/teamup.session-manager.json",
	}
	if len(RemovedKeys) != len(reasons) {
		t.Fatal("removed-key table changed without text coverage")
	}
	for key, reason := range reasons {
		_, _, problems := decodeSettings([]byte(`{"format_version":2,"` + key + `":0}`))
		if len(problems) != 1 || problems[0].String() != "settings.json: "+key+": "+reason {
			t.Fatalf("%s: %v", key, problems)
		}
	}
}
