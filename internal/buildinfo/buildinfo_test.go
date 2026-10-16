package buildinfo

import (
	"runtime/debug"
	"testing"
)

func TestCurrent(t *testing.T) {
	got := Current()
	if got.Name != Name {
		t.Fatalf("Name = %q, want %q", got.Name, Name)
	}
	if got.Version == "" || got.Commit == "" || got.BuildTime == "" {
		t.Fatalf("Current() returned an empty field: %#v", got)
	}
}

func TestCompareIdentity(t *testing.T) {
	a, b := Identity{Revision: "0123456789abcdef0123456789abcdef01234567"}, Identity{Revision: "fedcba9876543210fedcba9876543210fedcba98"}
	dirty := Identity{Revision: a.Revision, Dirty: true}
	for name, test := range map[string]struct {
		server    Identity
		connector *Identity
		want      string
	}{
		"same":                  {a, &a, "same"},
		"different":             {a, &b, "different"},
		"no report":             {a, nil, "unknown"},
		"dirty connector":       {a, &dirty, "unknown"},
		"dirty server":          {dirty, &a, "unknown"},
		"dev connector":         {a, &Identity{Revision: "unknown", Dirty: true}, "unknown"},
		"short revision":        {a, &Identity{Revision: "abc1234"}, "unknown"},
		"uppercase revision":    {a, &Identity{Revision: "0123456789ABCDEF0123456789ABCDEF01234567"}, "unknown"},
		"unknown not dirty bit": {a, &Identity{Revision: "unknown"}, "unknown"},
	} {
		if got := CompareIdentity(test.server, test.connector); got != test.want {
			t.Errorf("%s = %q, want %q", name, got, test.want)
		}
	}
}

func TestIdentityFromTheStampAndTheEmbeddedVCSSettings(t *testing.T) {
	rev, other := "0123456789abcdef0123456789abcdef01234567", "fedcba9876543210fedcba9876543210fedcba98"
	vcs := func(revision, modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "-buildmode", Value: "exe"}, {Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: revision}, {Key: "vcs.modified", Value: modified}}
	}
	for name, test := range map[string]struct {
		commit   string
		settings []debug.BuildSetting
		want     Identity
	}{
		"release, no VCS settings":          {rev, nil, Identity{Revision: rev}},
		"release, same clean tree":          {rev, vcs(rev, "false"), Identity{Revision: rev}},
		"release, modified tree":            {rev, vcs(rev, "true"), Identity{Revision: rev, Dirty: true}},
		"release, revision disagrees":       {rev, vcs(other, "false"), Identity{Revision: rev, Dirty: true}},
		"dev, clean checkout":               {"unknown", vcs(rev, "false"), Identity{Revision: rev}},
		"dev, modified checkout":            {"unknown", vcs(rev, "true"), Identity{Revision: rev, Dirty: true}},
		"dev, modified flag missing":        {"unknown", []debug.BuildSetting{{Key: "vcs.revision", Value: rev}}, Identity{Revision: rev, Dirty: true}},
		"dev, no VCS settings":              {"unknown", nil, Identity{Revision: "unknown", Dirty: true}},
		"dev, short embedded revision":      {"unknown", vcs("abc1234", "false"), Identity{Revision: "unknown", Dirty: true}},
		"short stamp, clean embedded":       {"abc1234", vcs(rev, "false"), Identity{Revision: rev}},
		"short stamp, no VCS settings":      {"abc1234", nil, Identity{Revision: "abc1234", Dirty: true}},
		"uppercase stamp is not a revision": {"0123456789ABCDEF0123456789ABCDEF01234567", nil, Identity{Revision: "0123456789ABCDEF0123456789ABCDEF01234567", Dirty: true}},
	} {
		if got := identityFrom(test.commit, test.settings); got != test.want {
			t.Errorf("%s = %+v, want %+v", name, got, test.want)
		}
	}
	// A clean checkout's dev build is comparable with a stamped server.
	devClean := identityFrom("unknown", vcs(rev, "false"))
	if got := CompareIdentity(Identity{Revision: rev}, &devClean); got != "same" {
		t.Fatalf("dev build of the same clean revision = %q", got)
	}
	if got := CompareIdentity(Identity{Revision: other}, &devClean); got != "different" {
		t.Fatalf("dev build of another clean revision = %q", got)
	}
}
