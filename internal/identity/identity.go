// Package identity creates and validates opaque Teamup public resource IDs.
package identity

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	randomBytes  = 16
	encodedChars = 26
)

const crockfordAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

var crockford = base32.NewEncoding(crockfordAlphabet).WithPadding(base32.NoPadding)

// Generate returns a new cryptographically random public ID for prefix.
func Generate(prefix string) (string, error) {
	return GenerateFrom(prefix, rand.Reader)
}

// GenerateFrom returns a new public ID using reader as its entropy source.
// It exists so deterministic tests can exercise the exact encoding.
func GenerateFrom(prefix string, reader io.Reader) (string, error) {
	if err := validatePrefix(prefix); err != nil {
		return "", err
	}
	if reader == nil {
		return "", errors.New("identity: nil entropy reader")
	}

	raw := make([]byte, randomBytes)
	if _, err := io.ReadFull(reader, raw); err != nil {
		return "", fmt.Errorf("identity: read entropy: %w", err)
	}
	return prefix + "_" + crockford.EncodeToString(raw), nil
}

// Validate verifies that id has the requested prefix and the canonical
// lowercase 128-bit Crockford-base32 representation.
func Validate(id, prefix string) error {
	if err := validatePrefix(prefix); err != nil {
		return err
	}
	wantLength := len(prefix) + 1 + encodedChars
	if len(id) != wantLength || !strings.HasPrefix(id, prefix+"_") {
		return fmt.Errorf("identity: invalid %q ID shape", prefix)
	}
	encoded := id[len(prefix)+1:]
	for _, char := range encoded {
		if !strings.ContainsRune(crockfordAlphabet, char) {
			return fmt.Errorf("identity: invalid %q ID character %q", prefix, char)
		}
	}
	decoded, err := crockford.DecodeString(encoded)
	if err != nil || len(decoded) != randomBytes {
		return fmt.Errorf("identity: invalid %q ID encoding", prefix)
	}
	if crockford.EncodeToString(decoded) != encoded {
		return fmt.Errorf("identity: non-canonical %q ID encoding", prefix)
	}
	return nil
}

func validatePrefix(prefix string) error {
	if prefix == "" {
		return errors.New("identity: empty prefix")
	}
	for index, char := range prefix {
		if char >= 'a' && char <= 'z' {
			continue
		}
		if index > 0 && char >= '0' && char <= '9' {
			continue
		}
		return fmt.Errorf("identity: invalid prefix %q", prefix)
	}
	return nil
}
