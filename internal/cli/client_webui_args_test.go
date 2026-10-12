package cli

import (
	"slices"
	"testing"
)

func TestWebUIArguments(t *testing.T) {
	for _, test := range []struct {
		args []string
		want []string
		ok   bool
	}{
		{nil, nil, true},
		{[]string{"--listen", "127.0.0.1:7326"}, []string{"--listen", "127.0.0.1:7326"}, true},
		{[]string{"--listen=0.0.0.0:7326"}, []string{"--listen", "0.0.0.0:7326"}, true},
		{[]string{"--listen", "7326"}, nil, false},
		{[]string{"--listen"}, nil, false},
		{[]string{"--port", "7326"}, nil, false},
	} {
		got, err := webuiArguments(test.args)
		if (err == nil) != test.ok || !slices.Equal(got, test.want) {
			t.Errorf("webuiArguments(%q) = %q, %v", test.args, got, err)
		}
	}
}
