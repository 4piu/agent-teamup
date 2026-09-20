package identity

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestGenerateFromDeterministicReader(t *testing.T) {
	entropy := []byte{
		0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
		0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f,
	}

	got, err := GenerateFrom("prj", bytes.NewReader(entropy))
	if err != nil {
		t.Fatalf("GenerateFrom: %v", err)
	}
	const want = "prj_000g40r40m30e209185gr38e1w"
	if got != want {
		t.Fatalf("GenerateFrom = %q, want %q", got, want)
	}
	if err := Validate(got, "prj"); err != nil {
		t.Fatalf("Validate generated ID: %v", err)
	}
}

func TestGenerateFromRequiresFullEntropy(t *testing.T) {
	_, err := GenerateFrom("mem", bytes.NewReader(make([]byte, randomBytes-1)))
	if err == nil {
		t.Fatal("GenerateFrom succeeded with short entropy")
	}
}

func TestValidateRejectsNonCanonicalIDs(t *testing.T) {
	valid, err := GenerateFrom("mem", bytes.NewReader(make([]byte, randomBytes)))
	if err != nil {
		t.Fatal(err)
	}

	tests := []string{
		strings.ToUpper(valid),
		"prj_" + valid[4:],
		valid[:len(valid)-1],
		valid[:len(valid)-1] + "i",
		valid[:len(valid)-1] + "1", // non-zero base32 padding bits
	}
	for _, candidate := range tests {
		if err := Validate(candidate, "mem"); err == nil {
			t.Errorf("Validate(%q) succeeded", candidate)
		}
	}
}

func TestInvalidPrefixAndReader(t *testing.T) {
	if _, err := GenerateFrom("Bad", bytes.NewReader(make([]byte, randomBytes))); err == nil {
		t.Fatal("GenerateFrom accepted invalid prefix")
	}
	if _, err := GenerateFrom("prj", nil); err == nil {
		t.Fatal("GenerateFrom accepted nil reader")
	}
	if err := Validate("anything", ""); err == nil {
		t.Fatal("Validate accepted empty prefix")
	}
}

func TestEntropyErrorIsWrapped(t *testing.T) {
	want := errors.New("entropy unavailable")
	_, err := GenerateFrom("prj", errorReader{err: want})
	if !errors.Is(err, want) {
		t.Fatalf("GenerateFrom error = %v, want wrapped %v", err, want)
	}
}

type errorReader struct {
	err error
}

func (reader errorReader) Read([]byte) (int, error) {
	return 0, reader.err
}
