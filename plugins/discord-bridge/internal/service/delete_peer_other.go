//go:build !linux

package service

import "net"

func deletePeerIsOwner(net.Conn) bool { return false }
