package configprovider

import (
	"fmt"
	"strings"
	"testing"
)

func TestUsageWarnPercent(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int64
		bad  bool
	}{
		{"", 80, false}, {"0", 0, true}, {"1", 1, false}, {"100", 100, false}, {"101", 0, true}, {`"80"`, 0, true},
	} {
		t.Run(fmt.Sprintf("value=%s", tc.raw), func(t *testing.T) {
			root := newRoot(t)
			if tc.raw != "" {
				put(t, root, settingsFile, `{"format_version":2,"usage_warn_percent":`+tc.raw+`}`)
			}
			p, problems := Open(root, Options{})
			if tc.bad {
				_, problems = Check(root, nil)
			}
			if tc.bad {
				if len(problems) != 1 || !strings.Contains(problems[0].String(), "usage_warn_percent") {
					t.Fatalf("problems: %v", problems)
				}
				return
			}
			if p == nil || len(problems) != 0 {
				t.Fatalf("open: %v", problems)
			}
			var found bool
			for _, e := range p.Entries() {
				if e.Key == "usage_warn_percent" {
					found = true
					if e.Running != tc.want || e.Default != int64(80) {
						t.Fatalf("entry: %+v", e)
					}
				}
			}
			if !found {
				t.Fatal("missing entry")
			}
			key, ok := keyByName("usage_warn_percent")
			if !ok || key.StartOnly || key.Meaning != "Usage percent at which the page warns that an app's limit window is nearly used." {
				t.Fatalf("key: %+v", key)
			}
			put(t, root, settingsFile, `{"format_version":2,"usage_warn_percent":90}`)
			if r := p.Reload(); !r.Applied || len(r.Problems) != 0 {
				t.Fatalf("reload: %+v", r)
			}
			if p.Running().Room.Value("usage_warn_percent") != int64(90) {
				t.Fatal("live value not applied")
			}
		})
	}
}
