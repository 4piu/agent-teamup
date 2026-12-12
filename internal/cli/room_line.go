package cli

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strconv"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// SavedRoomAddress reads the configured Web UI address.
func SavedRoomAddress(root string) string {
	data, err := configprovider.ReadPluginSettings(filepath.Join(root, ".teamup", "config"), "teamup.webui")
	if err != nil {
		return ""
	}
	listen := struct {
		Host      string         `json:"listen_host"`
		Port      webserver.Port `json:"port"`
		PublicURL string         `json:"public_url"`
	}{Host: "127.0.0.1"}
	if json.Unmarshal(data, &listen) != nil {
		return ""
	}
	if listen.PublicURL != "" {
		return listen.PublicURL
	}
	if listen.Port < 1 || listen.Port > 65535 {
		return ""
	}
	if listen.Host == "0.0.0.0" || listen.Host == "::" {
		listen.Host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(listen.Host, strconv.Itoa(int(listen.Port))) + "/"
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
