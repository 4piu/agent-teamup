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
	"strings"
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

// ciCompact is a JSON body without its spaces and line ends.
func ciCompact(body string) string {
	return strings.NewReplacer(" ", "", "\n", "").Replace(body)
}

// ciSettled sends with a new key each try until the answer is not "<app> is busy.",
// for up to 10 s: a turn that has just ended is reported idle a moment before the
// host takes input again. It returns the answer, how long the app stayed busy and
// how long the last try took.
func ciSettled(t *testing.T, send func(key string) apiResult, base, app string) (res apiResult, busyFor, lastTook time.Duration) {
	t.Helper()
	begin := time.Now()
	for try := 0; ; try++ {
		at := time.Now()
		res = send(fmt.Sprintf("%s-try-%d", base, try))
		if !strings.Contains(string(res.Body), app+" is busy.") || time.Since(begin) > 10*time.Second {
			return res, at.Sub(begin), time.Since(at)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
