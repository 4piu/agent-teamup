package main

import "testing"

func TestParseArguments(t *testing.T) {
	for _, test := range []struct {
		args []string
		want string
		ok   bool
	}{
		{nil, "", true},
		{[]string{"--listen", "127.0.0.1:7326"}, "127.0.0.1:7326", true},
		{[]string{"--listen=0.0.0.0:7326"}, "0.0.0.0:7326", true},
		{[]string{"--listen"}, "", false},
		{[]string{"--listen="}, "", false},
		{[]string{"--port", "7326"}, "", false},
		{[]string{"--listen", "a:1", "extra"}, "", false},
	} {
		got, err := parseArguments(test.args)
		if (err == nil) != test.ok || got != test.want {
			t.Errorf("parseArguments(%q) = %q, %v", test.args, got, err)
		}
	}
}
