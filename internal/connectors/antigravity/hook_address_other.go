//go:build !darwin && !windows

package antigravity

import "strconv"

func resolveHookAddress(euid int, roomID, conversationID string) (string, error) {
	return "@teamup-agy-v1-u" + strconv.Itoa(euid) + "-" + roomID + "-" + conversationID, nil
}
