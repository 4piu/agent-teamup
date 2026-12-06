//go:build !linux && !darwin && !windows

package antigravity

import "errors"

func listenHook(string, string, int, *port) (*hookListener, error) {
	return nil, errors.New("Antigravity hooks need Linux abstract sockets")
}
