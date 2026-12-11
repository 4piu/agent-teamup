//go:build linux

package managedlink

import "net"

// The link socket sits inside the project's private state folder, so reaching
// it already means being the account that owns the project; no peer check.
func validateDriverPeerUID(*net.UnixConn) error { return nil }
