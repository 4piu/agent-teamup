package antigravity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"regexp"
	"sync"
	"time"
)

var batchIDPattern = regexp.MustCompile(`^bat_[0-9a-z]{26}$`)

// hookListener is the connector's hook socket for one conversation (AB-4).
type hookListener struct {
	listener net.Listener
	wg       sync.WaitGroup
	once     sync.Once
}

func (l *hookListener) Close() {
	l.once.Do(func() {
		_ = l.listener.Close()
		l.wg.Wait()
	})
}

// serve accepts requests until the listener closes.
func (l *hookListener) serve(conversation string, euid int, port *port, peerUID func(net.Conn) (uint32, bool)) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for {
			connection, err := l.listener.Accept()
			if err != nil {
				return
			}
			l.wg.Add(1)
			go func() {
				defer l.wg.Done()
				defer connection.Close()
				if peerUID != nil {
					if uid, ok := peerUID(connection); !ok || uid != uint32(euid) {
						return
					}
				}
				serveHookConnection(connection, conversation, port)
			}()
		}
	}()
}

// serveHookConnection reads one request line, answers within 1 s, and closes
// without an answer for anything malformed (AB-4).
func serveHookConnection(connection net.Conn, conversation string, port *port) {
	_ = connection.SetDeadline(time.Now().Add(hookServeTimeout))
	line, err := bufio.NewReaderSize(io.LimitReader(connection, hookRequestMaxBytes+1), hookRequestMaxBytes+1).ReadBytes('\n')
	if err != nil || len(line) > hookRequestMaxBytes {
		return
	}
	request, ok := decodeHookRequest(line)
	if !ok || request.ConversationID != conversation {
		return
	}
	answer := port.HandleHook(request)
	reply, err := json.Marshal(hookAnswer{Print: json.RawMessage(answer)})
	if err != nil {
		return
	}
	_, _ = connection.Write(append(reply, '\n'))
}

func decodeHookRequest(line []byte) (HookRequest, bool) {
	var request HookRequest
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.More() {
		return HookRequest{}, false
	}
	if request.V != 1 || !validHookEvent(request.Event) || !IsConversationID(request.ConversationID) ||
		request.BatchIDs == nil || len(request.BatchIDs) > hookMaxBatchIDs {
		return HookRequest{}, false
	}
	if _, err := time.Parse(time.RFC3339Nano, request.ObservedAt); err != nil {
		return HookRequest{}, false
	}
	seen := map[string]bool{}
	for _, id := range request.BatchIDs {
		if !batchIDPattern.MatchString(id) || seen[id] {
			return HookRequest{}, false
		}
		seen[id] = true
	}
	for _, n := range []*int{request.InvocationNum, request.ExecutionNum} {
		if n != nil && *n < 0 {
			return HookRequest{}, false
		}
	}
	return request, true
}
