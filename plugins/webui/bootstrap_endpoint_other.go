//go:build !darwin && !windows

package webui

import (
	"fmt"
	"os"
)

func coreEndpoint(projectID string) string {
	return fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), projectID)
}
