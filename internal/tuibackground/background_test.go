package tuibackground

import (
	"testing"
)

func TestColorFGBGDark(t *testing.T) {
	for _, c := range []struct {
		value      string
		dark, isOK bool
	}{
		{"15;0", true, true}, {"0;15", false, true}, {"0;7", false, true}, {"7;8", true, true},
		{"0;default;6", true, true}, {"", false, false}, {"15;x", false, false}, {"15;", false, false},
	} {
		dark, ok := colorFGBGDark(c.value)
		if dark != c.dark || ok != c.isOK {
			t.Errorf("colorFGBGDark(%q)=%v,%v want %v,%v", c.value, dark, ok, c.dark, c.isOK)
		}
	}
}

func TestParseBackgroundReply(t *testing.T) {
	for _, c := range []struct {
		reply      string
		dark, isOK bool
	}{
		{"\x1b]11;rgb:ffff/ffff/ffff\x07", false, true},
		{"\x1b]11;rgb:0000/0000/0000\x1b\\", true, true},
		{"\x1b]11;rgb:ff/ff/ff\x07", false, true},
		{"\x1b]11;rgb:1e1e/1e1e/2e2e\x07", true, true},
		{"\x1b]11;rgb:ffff/ffff", false, false},
		{"\x1b]11;rgb:ffff/ffff/ffff", false, false},
		{"\x1b]11;rgb:zz/00/00\x07", false, false},
		{"", false, false},
	} {
		dark, ok := parseBackgroundReply(c.reply)
		if dark != c.dark || ok != c.isOK {
			t.Errorf("parseBackgroundReply(%q)=%v,%v want %v,%v", c.reply, dark, ok, c.dark, c.isOK)
		}
	}
}

func TestBackgroundWithoutTerminalIsDarkWithoutQuery(t *testing.T) {
	env := func(k string) string { return map[string]string{"TERM": "xterm-256color"}[k] }
	if !Dark(env, nil, nil, backgroundWait) {
		t.Fatal("no terminal must give dark")
	}
	for _, c := range []struct {
		fgbg string
		dark bool
	}{{"15;0", true}, {"0;15", false}} {
		env := func(k string) string { return map[string]string{"TERM": "xterm-256color", "COLORFGBG": c.fgbg}[k] }
		if got := Dark(env, nil, nil, backgroundWait); got != c.dark {
			t.Errorf("COLORFGBG=%s dark=%v want %v", c.fgbg, got, c.dark)
		}
	}
}
