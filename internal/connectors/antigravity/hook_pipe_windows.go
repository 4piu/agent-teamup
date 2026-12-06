package antigravity

import (
	"context"
	"errors"
	"net"

	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func resolveHookAddress(_ int, roomID, conversationID string) (string, error) {
	if err := identity.Validate(roomID, "prj"); err != nil {
		return "", err
	}
	if !IsConversationID(conversationID) {
		return "", errors.New("invalid Antigravity hook conversation ID")
	}
	sid, err := project.CurrentUserSID()
	if err != nil {
		return "", err
	}
	return "\\\\.\\pipe\\teamup-agy-v1-" + sid.String() + "-" + roomID + "-" + conversationID, nil
}

func dialHook(ctx context.Context, address string) (net.Conn, error) {
	connection, _, err := localruntime.DialUserPipe(ctx, address)
	return connection, err
}

func listenHook(address, conversation string, _ int, port *port) (*hookListener, error) {
	listener, err := localruntime.ListenUserPipe(address)
	if err != nil {
		return nil, err
	}
	hook := &hookListener{listener: listener}
	// The pipe listener verifies each client's SID before returning it.
	hook.serve(conversation, 0, port, nil)
	return hook, nil
}
