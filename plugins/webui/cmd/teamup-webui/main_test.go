package main

import (
	"os"
	"testing"
)

func TestParseArguments(t *testing.T) {
	for _, test := range []struct {
		args []string
		want arguments
		ok   bool
	}{
		{nil, arguments{}, true},
		{[]string{"--listen", "127.0.0.1:7326"}, arguments{listen: "127.0.0.1:7326"}, true},
		{[]string{"--listen=0.0.0.0:7326"}, arguments{listen: "0.0.0.0:7326"}, true},
		{[]string{"--public-url", "https://example.com/teamup/"}, arguments{publicURL: "https://example.com/teamup/"}, true},
		{[]string{"--public-url=https://example.com/a/", "--listen", "127.0.0.1:7326"}, arguments{listen: "127.0.0.1:7326", publicURL: "https://example.com/a/"}, true},
		{[]string{"--listen"}, arguments{}, false},
		{[]string{"--listen="}, arguments{}, false},
		{[]string{"--public-url"}, arguments{}, false},
		{[]string{"--port", "7326"}, arguments{}, false},
		{[]string{"--listen", "a:1", "extra"}, arguments{}, false},
		{[]string{"--listen", "a:1", "--listen", "b:2"}, arguments{}, false},
	} {
		got, err := parseArguments(test.args)
		if (err == nil) != test.ok || got != test.want {
			t.Errorf("parseArguments(%q) = %+v, %v", test.args, got, err)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if isTerminal(file) {
		t.Fatal("a regular file is a terminal")
	}
}
