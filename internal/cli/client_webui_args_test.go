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
		{[]string{"--public-url", "https://example.com/teamup/"}, []string{"--public-url", "https://example.com/teamup/"}, true},
		{[]string{"--public-url=https://example.com/a/", "--listen=127.0.0.1:7326"}, []string{"--public-url", "https://example.com/a/", "--listen", "127.0.0.1:7326"}, true},
		{[]string{"--public-url", "example.com/teamup/"}, nil, false},
		{[]string{"--public-url", "ftp://example.com/"}, nil, false},
		{[]string{"--public-url"}, nil, false},
		{[]string{"--listen", "127.0.0.1:1", "--listen", "127.0.0.1:2"}, nil, false},
	} {
		got, err := webuiArguments(test.args)
		if (err == nil) != test.ok || !slices.Equal(got, test.want) {
			t.Errorf("webuiArguments(%q) = %q, %v", test.args, got, err)
		}
	}
}
