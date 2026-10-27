//go:build acceptance

package p2config

import "testing"

// Pure table check of the refusal classifier (A7). It runs no room.
func TestRefusalClassifier(t *testing.T) {
	reload := []string{"config", "reload"}
	set := []string{"config", "set", "excerpt_bytes", "1"}
	for _, c := range []struct {
		name    string
		args    []string
		out, er string
		code    int
		ok      bool
	}{
		{"reload refused", reload, "Nothing applied.\nsettings.json: k: bad\n", "", 1, true},
		{"reload refused wrong text", reload, "something else\n", "", 1, false},
		{"reload exit 0 with refusal text", reload, "Nothing applied.\n", "", 0, false},
		{"reload arbitrary failure exit 2", reload, "Nothing applied.\n", "", 2, false},
		{"reload refused but empty", reload, "", "", 1, false},
		{"set refused names key", set, "", "teamup: excerpt_bytes: must be at least 64", 1, true},
		{"set refused without key", set, "", "teamup: failed", 1, false},
		{"set exit 2", set, "", "excerpt_bytes", 2, false},
		{"set applied", set, "Saved configuration abc.", "", 0, false},
	} {
		if err := refusalError(c.args, c.out, c.er, c.code); (err == nil) != c.ok {
			t.Errorf("%s: got %v, want ok=%v", c.name, err, c.ok)
		}
	}
}
