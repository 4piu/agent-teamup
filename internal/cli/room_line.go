package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// SavedRoomAddress reads the configured Web UI address.
func SavedRoomAddress(root string) string {
	if addresses := savedRoomAddresses(root); len(addresses) != 0 {
		return addresses[0]
	}
	return ""
}

func savedRoomAddresses(root string) []string {
	data, err := configprovider.ReadPluginSettings(filepath.Join(root, ".teamup", "config"), "teamup.webui")
	if err != nil {
		return nil
	}
	listen := struct {
		Host      string         `json:"listen_host"`
		Port      webserver.Port `json:"port"`
		PublicURL string         `json:"public_url"`
	}{Host: "127.0.0.1"}
	if json.Unmarshal(data, &listen) != nil {
		return nil
	}
	return webserver.PageAddresses(listen.Host, int(listen.Port), listen.PublicURL)
}

// RoomJobNotice describes the lifetime of a room that remains in a Windows job.
const RoomJobNotice = "The room stops when the program that started this command ends, because Windows keeps them together here."

// RoomRunningLine describes how to open a running room without launching a client.
func RoomRunningLine(ctx context.Context, root string) string {
	selection, err := toolchain.Read(root)
	// The foreground Web UI client is available when selected in the toolchain.
	if _, enabled := selection.Plugins["teamup.webui"]; err != nil || !enabled {
		return "Room running."
	}
	addresses := roomAddresses(ctx, root)
	if len(addresses) == 0 {
		return "Room running. Open it with: teamup open"
	}
	line := "Room running. Open it at " + addresses[0]
	if len(addresses) > 1 {
		line += "\nFrom another machine: " + strings.Join(addresses[1:], ", ")
	}
	return line
}

func roomAddresses(ctx context.Context, root string) []string {
	if selected, err := project.Discover(ctx, root); err == nil {
		_, status, err := webserver.Inspect(root, selected.Binding.ProjectID)
		if err == nil && status != nil {
			return status.Addresses(webserver.DataDirectory(root))
		}
	}
	return savedRoomAddresses(root)
}
