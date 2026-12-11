package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

// SavedRoomAddress reads the Web UI's persistent default listen port.
func SavedRoomAddress(root string) string {
	data, err := os.ReadFile(filepath.Join(root, ".teamup", "data", "plugins", "teamup.webui", "listen.json"))
	if err != nil {
		return ""
	}
	var listen struct {
		Port int `json:"port"`
	}
	if json.Unmarshal(data, &listen) != nil || listen.Port < 1 || listen.Port > 65535 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/", listen.Port)
}

// RoomJobNotice describes the lifetime of a room that remains in a Windows job.
const RoomJobNotice = "The room stops when the program that started this command ends, because Windows keeps them together here."

// RoomRunningLine describes how to open a running room without launching a client.
func RoomRunningLine(root string) string {
	selection, err := toolchain.Read(root)
	// The foreground Web UI client is available when selected in the toolchain.
	if _, enabled := selection.Plugins["teamup.webui"]; err != nil || !enabled {
		return "Room running."
	}
	if address := SavedRoomAddress(root); address != "" {
		return "Room running. Open it at " + address
	}
	return "Room running. Open it with: teamup open"
}
