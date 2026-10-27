// Package connectorprotocol defines the room bootstrap protocol shared by
// shipping connectors, operator clients, and managed workers.
package connectorprotocol

import "strconv"

// BuildProtocol is a string so acceptance can build a deliberately newer
// connector with -ldflags '-X .../internal/connectorprotocol.BuildProtocol=2'.
// Shipping builds leave it at 1.
var BuildProtocol = "1"

func Current() int {
	value, err := strconv.Atoi(BuildProtocol)
	if err != nil || value < 1 {
		return 0
	}
	return value
}
