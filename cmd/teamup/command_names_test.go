package main

import (
	"errors"
	"testing"
)

func TestRemovedCommandNamesFailBeforeCoreLookup(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, test := range []struct {
		argv []string
		name string
	}{
		{[]string{"worker", "list"}, "worker"},
		{[]string{"chat", "status"}, "chat"},
		{[]string{"diagnostics"}, "diagnostics"},
		{[]string{"destroy", "--yes"}, "destroy"},
		{[]string{"webui"}, "webui"},
		{[]string{"server", "up", "-d"}, "server up"},
		{[]string{"server", "down"}, "server down"},
		{[]string{"server", "status"}, "server status"},
		{[]string{"enable", "id"}, "enable"},
		{[]string{"disable", "id"}, "disable"},
		{[]string{"configure", "id"}, "configure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := run(test.argv)
			var usage usageError
			want := "Unknown command \"" + test.name + "\". See \"teamup help\"."
			if !errors.As(err, &usage) || err.Error() != want {
				t.Fatalf("got %v, want usage error %q", err, want)
			}
		})
	}
}
