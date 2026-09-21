package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestProxyModeRejectsIncompletePrivateLaunch(t *testing.T) {
	for _, test := range []struct {
		args []string
		env  map[string]string
		code int
	}{
		{nil, nil, 2},
		{[]string{"proxy"}, nil, 2},
		{[]string{"proxy", "--teamup-bin", "relative", "--codex-bin", "/bin/codex"}, nil, 1},
		{[]string{"proxy", "--teamup-bin", "/bin/teamup", "--codex-bin", "/bin/codex"}, nil, 1},
	} {
		var stderr bytes.Buffer
		getenv := func(key string) string { return test.env[key] }
		code := run(context.Background(), test.args, strings.NewReader(""), &bytes.Buffer{}, &stderr, getenv, func() (string, error) { return "/tmp", nil })
		if code != test.code || stderr.Len() == 0 {
			t.Fatalf("args=%v code=%d stderr=%q", test.args, code, stderr.String())
		}
	}
}
