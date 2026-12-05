//go:build linux

package localruntime

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/4piu/agent-teamup/internal/identity"
)

const maxAbstractUnixSocketAddressBytes = 108

// AbstractEndpoint returns the deterministic Linux abstract Unix socket
// address for a project and effective UID. The leading @ is Go's spelling for
// the leading NUL byte in the kernel address.
func AbstractEndpoint(projectID string, euid int) (string, error) {
	if err := identity.Validate(projectID, "prj"); err != nil {
		return "", fmt.Errorf("local runtime: invalid project ID: %w", err)
	}
	if euid < 0 {
		return "", errors.New("local runtime: effective UID must not be negative")
	}
	if uint64(euid) > uint64(^uint32(0)) {
		return "", errors.New("local runtime: effective UID exceeds Linux UID range")
	}
	address := "@teamup-v1-u" + strconv.Itoa(euid) + "-" + projectID
	if len(address) > maxAbstractUnixSocketAddressBytes {
		return "", fmt.Errorf("local runtime: abstract Unix socket address is %d bytes; maximum is %d", len(address), maxAbstractUnixSocketAddressBytes)
	}
	return address, nil
}

// ValidateAbstractEndpoint verifies that address is precisely the deterministic
// abstract Unix socket address for projectID and euid.
func ValidateAbstractEndpoint(projectID string, euid int, address string) error {
	if !strings.HasPrefix(address, "@") {
		return errors.New("local runtime: abstract Unix socket address must start with @")
	}
	if strings.IndexByte(address, 0) >= 0 {
		return errors.New("local runtime: abstract Unix socket address contains NUL")
	}
	if len(address) > maxAbstractUnixSocketAddressBytes {
		return fmt.Errorf("local runtime: abstract Unix socket address is %d bytes; maximum is %d", len(address), maxAbstractUnixSocketAddressBytes)
	}
	want, err := AbstractEndpoint(projectID, euid)
	if err != nil {
		return err
	}
	if address != want {
		return fmt.Errorf("local runtime: abstract Unix socket address %q does not match project and effective UID", address)
	}
	return nil
}

func Endpoint(projectID string, euid int) (string, error) {
	return AbstractEndpoint(projectID, euid)
}

func ValidateEndpoint(projectID string, euid int, address string) error {
	return ValidateAbstractEndpoint(projectID, euid, address)
}

// ValidateSocketPath verifies a Linux abstract endpoint (wire name retained).
func ValidateSocketPath(path string) error {
	const prefix = "@teamup-v1-u"
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return errors.New("local runtime: invalid abstract Unix socket address")
	}
	uidText, projectID, ok := strings.Cut(rest, "-")
	if !ok {
		return errors.New("local runtime: invalid abstract Unix socket address")
	}
	uid, err := strconv.Atoi(uidText)
	if err != nil {
		return fmt.Errorf("local runtime: invalid endpoint UID: %w", err)
	}
	if uid != os.Geteuid() {
		return errors.New("local runtime: abstract endpoint UID does not match effective UID")
	}
	return ValidateAbstractEndpoint(projectID, uid, path)
}
