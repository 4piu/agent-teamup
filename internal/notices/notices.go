// Package notices exposes the third-party terms embedded in the Teamup base
// executable. Teamup's own project license is intentionally separate.
package notices

import (
	_ "embed"
	"io"
)

//go:embed THIRD_PARTY_NOTICES.txt
var thirdParty string

// ThirdParty returns the deterministic third-party notice inventory.
func ThirdParty() string {
	return thirdParty
}

// WriteThirdParty writes the complete inventory without interpretation.
func WriteThirdParty(writer io.Writer) error {
	_, err := io.WriteString(writer, thirdParty)
	return err
}
