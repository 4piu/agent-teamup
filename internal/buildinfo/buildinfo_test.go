package buildinfo

import "testing"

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

func TestCurrentIdentityIsDirtyUnlessStamped(t *testing.T) {
	saved := Commit
	defer func() { Commit = saved }()
	Commit = "unknown"
	if got := CurrentIdentity(); !got.Dirty || got.Revision != "unknown" {
		t.Fatalf("unstamped = %+v", got)
	}
	Commit = "0123456789abcdef0123456789abcdef01234567"
	if got := CurrentIdentity(); got.Dirty || got.Revision != Commit {
		t.Fatalf("stamped = %+v", got)
	}
}
