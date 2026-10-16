package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// The native queue can be listed, edited and deleted only through the Codex
// app-server protocol. A short-lived helper app-server started with the
// connector's own environment reads the same queue store that `codex queue`
// writes, so its calls act on the items the owning app-server will run.

const maximumQueuePages = 20

// queueRPCError is a JSON-RPC error answer: the server received the call and
// refused it, so the call had no effect.
type queueRPCError struct {
	code    int
	message string
}

func (failure *queueRPCError) Error() string {
	return fmt.Sprintf("codex app-server error %d: %s", failure.code, failure.message)
}

// unsupported reports an app-server that does not offer the queue methods.
func (failure *queueRPCError) unsupported() bool {
	message := strings.ToLower(failure.message)
	return failure.code == -32601 || strings.Contains(message, "method not found") ||
		strings.Contains(message, "unknown variant") || strings.Contains(message, "experimental")
}

func (failure *queueRPCError) notFound() bool {
	return strings.Contains(strings.ToLower(failure.message), "not found")
}

type queuedSubmission struct {
	ID    string `json:"id"`
	Input []struct {
		Text string `json:"text"`
	} `json:"input"`
}

type queueSession struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	reader  *bufio.Reader
	next    int
}

// openQueueSession starts the helper and completes the protocol handshake.
// The caller's context bounds the helper's whole life.
func openQueueSession(ctx context.Context, binary string) (*queueSession, error) {
	command := exec.CommandContext(ctx, binary, "app-server")
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	session := &queueSession{command: command, stdin: stdin, reader: bufio.NewReaderSize(stdout, 64<<10)}
	_, err = session.call("initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "teamup-connector", "title": nil, "version": "0"},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	if err == nil {
		err = session.send(map[string]any{"jsonrpc": "2.0", "method": "initialized"})
	}
	if err != nil {
		session.close()
		return nil, err
	}
	return session, nil
}

func (session *queueSession) close() {
	_ = session.stdin.Close()
	if session.command.Process != nil {
		_ = session.command.Process.Kill()
	}
	_ = session.command.Wait()
}

func (session *queueSession) send(frame map[string]any) error {
	raw, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_, err = session.stdin.Write(append(raw, '\n'))
	return err
}

// call sends one request and reads until its answer. Any failure other than a
// *queueRPCError leaves the effect of the call unknown.
func (session *queueSession) call(method string, params any) (json.RawMessage, error) {
	session.next++
	id := session.next
	if err := session.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		line, err := session.reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) == 0 && err != nil {
			return nil, err
		}
		var frame struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &frame) != nil || frame.ID == nil || frame.Method != "" || *frame.ID != id {
			if err != nil {
				return nil, err
			}
			continue
		}
		if frame.Error != nil {
			return nil, &queueRPCError{code: frame.Error.Code, message: frame.Error.Message}
		}
		if frame.Result == nil {
			return nil, errors.New("codex app-server answered without a result")
		}
		return frame.Result, nil
	}
}

func (session *queueSession) list(thread string) ([]queuedSubmission, error) {
	var items []queuedSubmission
	var cursor any
	for page := 0; page < maximumQueuePages; page++ {
		params := map[string]any{"threadId": thread}
		if cursor != nil {
			params["cursor"] = cursor
		}
		raw, err := session.call("thread/queue/list", params)
		if err != nil {
			return nil, err
		}
		var result struct {
			Data       []queuedSubmission `json:"data"`
			NextCursor *string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, err
		}
		items = append(items, result.Data...)
		if result.NextCursor == nil || *result.NextCursor == "" {
			return items, nil
		}
		cursor = *result.NextCursor
	}
	return nil, errors.New("codex queue list did not end")
}

func (session *queueSession) update(thread, id, text string) error {
	_, err := session.call("thread/queue/update", map[string]any{
		"threadId": thread, "queuedSubmissionId": id,
		"input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}},
	})
	return err
}

// delete reports whether the item was removed; false means it was already gone.
func (session *queueSession) delete(thread, id string) (bool, error) {
	raw, err := session.call("thread/queue/delete", map[string]any{"threadId": thread, "queuedSubmissionId": id})
	if err != nil {
		return false, err
	}
	var result struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return false, err
	}
	return result.Deleted, nil
}
