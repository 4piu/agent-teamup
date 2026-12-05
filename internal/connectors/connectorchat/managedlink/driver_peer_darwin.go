package managedlink

import (
	"errors"
	"net"
	"os"

	"github.com/4piu/agent-teamup/internal/connectors/internal/unixpeer"
)

func validateDriverPeerUID(connection *net.UnixConn) error {
	uid, _, err := unixpeer.Credentials(connection, false)
	if err != nil {
		return errors.New("inspect Managed link peer credentials")
	}
	if uid != uint32(os.Getuid()) {
		return errors.New("Managed link peer uid mismatch")
	}
	return nil
}
