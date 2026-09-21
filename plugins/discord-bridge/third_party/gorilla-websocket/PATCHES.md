# Local Gorilla WebSocket patch

This directory contains the production source files from
`github.com/gorilla/websocket` v1.5.3 under its original BSD-2-Clause license.

Teamup adds one narrow client-side extension:

- `Dialer.ReadLimit` configures `Conn.SetReadLimit` immediately after a
  successful WebSocket handshake and before the connection is returned.

The Discord bridge needs this because disgo v0.19.6 accepts a Gorilla
`*websocket.Dialer` but does not expose its established connection. Upstream's
ordinary API therefore cannot set a raw Gateway message limit at the required
point. Keep the fork's production logic otherwise byte-equivalent to v1.5.3
and remove the local replacement when an upstream dependency exposes an
equivalent hook. `doc.go` comments are normalized by Go 1.26 `gofmt`; this has
no runtime effect.
