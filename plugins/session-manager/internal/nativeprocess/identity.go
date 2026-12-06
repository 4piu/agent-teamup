// Package nativeprocess identifies local controller processes across manager restarts.
// Process identity is lifecycle evidence, never conversation or member identity.
package nativeprocess

import "runtime"

type Identity struct {
	PID        int    `json:"pid"`
	StartTicks uint64 `json:"start_ticks"`
	BootID     string `json:"boot_id"`
	GroupID    int    `json:"group_id"`
}

func (identity Identity) Valid() bool {
	return identity.PID > 0 && identity.StartTicks > 0 && (runtime.GOOS == "windows" ||
		identity.BootID != "" && identity.GroupID == identity.PID)
}
