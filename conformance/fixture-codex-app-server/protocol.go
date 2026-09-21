package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const maxProtocolLine = 1 << 20

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func decodeRequest(line []byte) (request, error) {
	if len(line) == 0 || len(line) > maxProtocolLine {
		return request{}, errors.New("invalid request size")
	}
	var value request
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return request{}, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return request{}, errors.New("trailing JSON value")
	}
	// Notifications intentionally omit an ID. The server loop ignores them;
	// accepting them here lets clients complete the required `initialized`
	// handshake without the fixture fabricating a parse-error response.
	if value.JSONRPC != "2.0" || value.Method == "" {
		return request{}, errors.New("invalid JSON-RPC request")
	}
	return value, nil
}

func decodeParams(raw json.RawMessage, destination any) error {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("trailing params value")
	}
	return nil
}

func marshalLine(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(data) > maxProtocolLine {
		return nil, fmt.Errorf("fixture response exceeds %d bytes", maxProtocolLine)
	}
	return append(data, '\n'), nil
}
