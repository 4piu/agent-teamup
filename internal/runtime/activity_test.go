//go:build linux

package runtime

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func activityResponse(status int, body string) *http.Response {
	recorder := httptest.NewRecorder()
	recorder.WriteHeader(status)
	_, _ = recorder.WriteString(body)
	return recorder.Result()
}

func TestActivityResultOnlyTrustsTheExactRefusal(t *testing.T) {
	if err := activityResult(activityResponse(http.StatusNoContent, "")); err != nil {
		t.Fatalf("204 = %v", err)
	}
	if err := activityResult(activityResponse(http.StatusServiceUnavailable,
		`{"error":{"code":"not_admitted_draining","message":"x","details":{}}}`)); !errors.Is(err, errNotAdmittedDraining) {
		t.Fatalf("refusal = %v", err)
	}
	for _, response := range []*http.Response{
		activityResponse(http.StatusServiceUnavailable, `{"error":{"code":"server_stopping","message":"x","details":{}}}`),
		activityResponse(http.StatusServiceUnavailable, `not json`),
		activityResponse(http.StatusInternalServerError, `{"error":{"code":"internal_error","message":"x","details":{}}}`),
		activityResponse(http.StatusOK, ``),
	} {
		if err := activityResult(response); err == nil || errors.Is(err, errNotAdmittedDraining) {
			t.Fatalf("HTTP %d was treated as admitted or as a safe refusal: %v", response.StatusCode, err)
		}
	}
}

type ensureUseFake struct {
	ensures, posts, refreshes int
	postResults               []error
	refreshErr                error
}

func (fake *ensureUseFake) run(t *testing.T) (Status, error) {
	t.Helper()
	instant := func() <-chan time.Time { c := make(chan time.Time, 1); c <- time.Time{}; return c }
	pre := "startup_grace"
	post := "active"
	return ensureUse(context.Background(),
		func() (Status, error) { fake.ensures++; return Status{SocketPath: "socket", Phase: &pre}, nil },
		func(string) error {
			result := fake.postResults[fake.posts]
			fake.posts++
			return result
		},
		func() (Status, error) { fake.refreshes++; return Status{Phase: &post}, fake.refreshErr },
		instant,
	)
}

func TestEnsureUseRetriesOnlyTheDefiniteRefusal(t *testing.T) {
	refused := &ensureUseFake{postResults: []error{errNotAdmittedDraining, nil}}
	status, err := refused.run(t)
	if err != nil || refused.ensures != 2 || refused.posts != 2 || *status.Phase != "active" {
		t.Fatalf("refusal retry: status=%v err=%v fake=%+v", status.Phase, err, refused)
	}
	lost := &ensureUseFake{postResults: []error{errors.New("record activity: connection reset")}}
	if _, err := lost.run(t); err == nil || lost.posts != 1 || lost.ensures != 1 || lost.refreshes != 0 {
		t.Fatalf("a lost response was replayed: err=%v fake=%+v", err, lost)
	}
}

func TestEnsureUseReturnsStatusAfterTheUse(t *testing.T) {
	ok := &ensureUseFake{postResults: []error{nil}}
	status, err := ok.run(t)
	if err != nil || status.Phase == nil || *status.Phase != "active" || ok.refreshes != 1 {
		t.Fatalf("status after use = %v err=%v", status.Phase, err)
	}
	unreadable := &ensureUseFake{postResults: []error{nil}, refreshErr: errors.New("status read failed")}
	status, err = unreadable.run(t)
	if !errors.Is(err, ErrUseStatusUnavailable) || unreadable.posts != 1 || *status.Phase != "startup_grace" {
		t.Fatalf("diagnostic failure after a recorded use: status=%v err=%v fake=%+v", status.Phase, err, unreadable)
	}
}
