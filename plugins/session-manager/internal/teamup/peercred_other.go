//go:build !linux

package teamup

import (
	"context"
	"errors"
	"net"
)

func dialVerifiedCore(context.Context, string) (net.Conn, error) {
	return nil, errors.New("Teamup core peer verification requires Linux")
}
