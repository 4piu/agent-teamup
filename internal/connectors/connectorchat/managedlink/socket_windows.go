package managedlink

import "errors"

func validateDriverSocket(string) error {
	return errors.New("Windows connector sockets are unavailable")
}
