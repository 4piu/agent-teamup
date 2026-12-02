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

func TestStartupWholeSettingsParseFailuresRefuse(t *testing.T) {
	for name, body := range map[string]string{
		"invalid JSON":  `{"format_version":2,"normal_delay_ms":`,
		"not object":    `[2,5000]`,
		"duplicate key": `{"format_version":2,"normal_delay_ms":5000,"normal_delay_ms":6000}`,
		"trailing data": `{"format_version":2,"normal_delay_ms":5000} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, settingsFile, body)
			_, problems := CheckWithOptions(root, Options{})
			if len(problems) != 1 || len(Refusals(problems)) != 1 {
				t.Fatalf("whole-file failure did not refuse parent preflight: %v", problems)
			}
			if p, ps := Open(root, Options{}); p != nil || len(ps) != 1 {
				t.Fatalf("whole-file failure started child on defaults: provider=%v problems=%v", p, ps)
			}
		})
	}
}

func TestSettingsProblemClassificationUsesKind(t *testing.T) {
	for _, tc := range []struct {
		problem Problem
		refuse  bool
	}{
		{Problem{File: settingsFile, Key: "duplicate", Kind: FileProblem}, true},
		{Problem{File: settingsFile, Kind: KeyProblem}, false},
		{Problem{File: templatesFile, Kind: FileProblem}, false},
	} {
		if got := Classify(tc.problem); got != tc.refuse {
			t.Fatalf("kind=%v file=%s key=%q: refuse=%v, want %v", tc.problem.Kind, tc.problem.File, tc.problem.Key, got, tc.refuse)
		}
	}
}

func TestStartupPerKeySettingsProblemsWarn(t *testing.T) {
	for name, field := range map[string]string{
		"unknown": `"unknown":true`,
		"removed": `"wake_coalesce_ms":2`,
		"retired": `"agents_after_server_restart":"off"`,
		"range":   `"excerpt_bytes":-1`,
		"type":    `"excerpt_bytes":"bad"`,
	} {
		t.Run(name, func(t *testing.T) {
			root := newRoot(t)
			put(t, root, settingsFile, `{"format_version":2,"normal_delay_ms":5000,`+field+`}`)
			_, problems := CheckWithOptions(root, Options{})
			if len(problems) != 1 || len(Refusals(problems)) != 0 {
				t.Fatalf("per-key failure refused parent preflight: %v", problems)
			}
			p, ps := Open(root, Options{})
			if p == nil || len(ps) != 0 || p.Running().Room.NormalDelayMS != 5000 || len(p.Current().Problems) != 1 {
				t.Fatalf("per-key warning lost valid settings: provider=%v problems=%v", p, ps)
			}
		})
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
		"reply_grace_ms":              "was removed; a deadline acts once, with no grace step; delete the key",
		"wake_retry_min_ms":           "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
		"wake_retry_max_ms":           "was removed; agents receive messages directly now, so there is no wake to retry; delete the key",
		"wake_inbox_bytes":            "was removed; delivered messages replace the wake summary; delete the key",
		"amend_ms":                    "was removed; there are no wake amendments any more; delete the key",
		"max_amendments":              "was removed; there are no wake amendments any more; delete the key",
		"wake_reminder_interval_ms":   "was removed; there is no periodic reminder wake any more; delete the key",
		"wake_coalesce_ms":            "was removed; replaced by normal_delay_ms",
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
		"land_message_bytes":          "was removed; a landed message is always shown whole; delete the key",
		"land_batch_bytes":            "was removed; a landing holds as many whole messages as the app accepts, up to land_message_count; delete the key",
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
