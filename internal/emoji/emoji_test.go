package emoji

import "testing"

func TestValidAcceptsFullyQualifiedEmoji(t *testing.T) {
	for name, value := range map[string]string{
		"thumbs up":         "\U0001F44D",
		"check mark":        "✅",
		"eyes":              "\U0001F440",
		"red heart":         "❤️",
		"tears of joy":      "\U0001F602",
		"party popper":      "\U0001F389",
		"flag":              "\U0001F1EF\U0001F1F5",
		"skin tone":         "\U0001F44D\U0001F3FD",
		"keycap":            "1️⃣",
		"ZWJ family":        "\U0001F468‍\U0001F469‍\U0001F467",
		"subdivision flag":  "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F",
		"ZWJ with modifier": "\U0001F9D1\U0001F3FD‍\U0001F4BB",
	} {
		if !Valid(value) {
			t.Errorf("%s %q was refused", name, value)
		}
	}
}

func TestValidRefusesAnythingElse(t *testing.T) {
	for name, value := range map[string]string{
		"letter":                  "a",
		"empty":                   "",
		"two emoji":               "\U0001F44D\U0001F44D",
		"unqualified heart":       "❤",
		"lone regional indicator": "\U0001F1EF",
		"lone skin tone modifier": "\U0001F3FD",
		"emoji with text":         "\U0001F44D ",
		"keycap without VS16":     "1⃣",
	} {
		if Valid(value) {
			t.Errorf("%s %q was accepted", name, value)
		}
	}
}

func TestVersionIsThePinnedEmojiRelease(t *testing.T) {
	if got := Version(); got != "18.0" {
		t.Fatalf("Version() = %q", got)
	}
}
