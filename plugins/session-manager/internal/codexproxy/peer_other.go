//go:build !linux

package codexproxy

import "net"

func validatePeerUID(*net.UnixConn) error { return nil }
