//go:build !windows

package toolchain

func CoreForLaunch(_, _, pinned string) (string, error) { return pinned, nil }
func IsVerifiedCoreCopy(string, string, string) bool    { return false }
func RetireCoreCopies(string) error                     { return nil }

func coreForProbe(_, pinned, _ string) (string, error) { return pinned, nil }
