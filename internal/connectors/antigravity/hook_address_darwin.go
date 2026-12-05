package antigravity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func resolveHookAddress(_ int, roomID, conversationID string) (string, error) {
	// The room endpoint supplies the verified per-user directory. The hook
	// socket belongs to the current user, and its basename encodes both IDs.
	roomEndpoint, err := localruntime.Endpoint(roomID, os.Geteuid())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(roomID + "-" + conversationID))
	address := filepath.Join(filepath.Dir(roomEndpoint), "teamup-agy-"+hex.EncodeToString(sum[:8])+".sock")
	if len(address) > 103 {
		return "", fmt.Errorf("local runtime: socket path is longer than 103 bytes: %s", address)
	}
	return address, nil
}
