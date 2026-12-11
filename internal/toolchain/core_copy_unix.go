//go:build !windows

package toolchain

func prepareCoreCopy(_, pinned string) (string, error) { return pinned, nil }
func IsCoreCopy(string, string) bool                   { return false }
func RetireCoreCopies(string) error                    { return nil }
