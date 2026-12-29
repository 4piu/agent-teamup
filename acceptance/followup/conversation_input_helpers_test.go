//go:build acceptance && (workerhost || managedagents)

package followup

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type ciReply struct {
	res apiResult
	err error
}

// ciCall sends one request as the operator with an exact Idempotency-Key
// (none when key is empty) and waits up to 30 s, so a room's 10 s wait ends
// first. It is safe to call from a goroutine.
func ciCall(f *fixture, owner, method, path, key string, body any) ciReply {
	socket := f.socket()
	if socket == "" {
		return ciReply{err: fmt.Errorf("no running room")}
	}
	transport := f.transport(socket)
	defer transport.CloseIdleConnections()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, err := http.NewRequest(method, "http://teamup.local"+path, bytes.NewReader(data))
	if err != nil {
		return ciReply{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "TeamupSession "+owner)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	response, err := (&http.Client{Transport: transport, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return ciReply{err: err}
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	return ciReply{res: apiResult{Status: response.StatusCode, Body: out}, err: err}
}

func ciSendPath(member string) string     { return "/v1/workers/" + member + "/conversation:send" }
func ciCommandsPath(member string) string { return "/v1/workers/" + member + "/app-commands" }

func ciOpenDB(t *testing.T, f *fixture) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.Join(f.teamup(), "data/room.sqlite3"), RawQuery: "mode=ro&_pragma=busy_timeout(10000)"}).String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func ciCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ciRefusal checks a refusal's status, code and, when given, message.
func ciRefusal(t *testing.T, what string, res apiResult, status int, code, message string) {
	t.Helper()
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(res.Body, &e)
	if res.Status != status || e.Error.Code != code || (message != "" && e.Error.Message != message) {
		t.Errorf("%s: want %d %s %q, got %d %s %q", what, status, code, message, res.Status, e.Error.Code, e.Error.Message)
	}
}

// ciJSONEqual compares two JSON documents by value, so formatting and a trailing
// line end don't matter and the bytes inside strings do.
func ciJSONEqual(got, want string) bool {
	var a, b any
	if json.Unmarshal([]byte(got), &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

// ciOutcomeIs reports whether a send's answer carries exactly this outcome.
func ciOutcomeIs(body, outcome string) bool {
	var doc struct {
		Outcome string `json:"outcome"`
	}
	return json.Unmarshal([]byte(body), &doc) == nil && doc.Outcome == outcome
}
