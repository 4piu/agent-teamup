package opencodebootstrap

import (
	"encoding/base32"
	"fmt"
	"strings"
)

const roomIDAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

var roomIDEncoding = base32.NewEncoding(roomIDAlphabet).WithPadding(base32.NoPadding)

// Room pins use the canonical public prj ID encoding, not a native session ID.
func validateRoomID(id string) error {
	if len(id) != len("prj_")+26 || !strings.HasPrefix(id, "prj_") {
		return fmt.Errorf("identity: invalid %q ID shape", "prj")
	}
	encoded := id[len("prj_"):]
	for _, char := range encoded {
		if !strings.ContainsRune(roomIDAlphabet, char) {
			return fmt.Errorf("identity: invalid %q ID character %q", "prj", char)
		}
	}
	decoded, err := roomIDEncoding.DecodeString(encoded)
	if err != nil || len(decoded) != 16 {
		return fmt.Errorf("identity: invalid %q ID encoding", "prj")
	}
	if roomIDEncoding.EncodeToString(decoded) != encoded {
		return fmt.Errorf("identity: non-canonical %q ID encoding", "prj")
	}
	return nil
}
