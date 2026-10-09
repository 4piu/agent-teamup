package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChatDismissPrintsTheReproducibleRetryBeforeSending(t *testing.T) {
	for _, invalid := range [][]string{
		{"dismiss", "mem_x"},
		{"dismiss", "--yes"},
		{"dismiss", "mem_x", "--yes", "--idempotency-key", "bad key"},
	} {
		if _, err := parseChat(invalid); err == nil {
			t.Fatalf("invalid arguments accepted: %v", invalid)
		}
	}

	var retry bytes.Buffer
	var bodies []string
	posts := 0
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method == http.MethodGet {
			if request.URL.Path != "/v1/members/mem_x" {
				t.Errorf("GET %s", request.URL.Path)
			}
			return chatTestResponse(`{"id":"mem_x","revision":7}`), nil
		}
		posts++
		if !strings.Contains(retry.String(), "--expected-revision 7 --idempotency-key dismiss-k") {
			t.Errorf("POST before the retry line was printed: %q", retry.String())
		}
		data, _ := io.ReadAll(request.Body)
		bodies = append(bodies, string(data))
		if posts == 1 {
			return nil, errors.New("lost dismiss response")
		}
		return chatTestResponse(`{"result":"dismissed","replayed":true,"dismissal_id":"dsm_x","member":{"id":"mem_x","membership":"dismissed"},"cleanup":{"state":"pending"}}`), nil
	})}}

	first, _ := parseChat([]string{"dismiss", "mem_x", "--yes", "--delete-native-session", "--idempotency-key", "dismiss-k"})
	_, err := client.dismiss(context.Background(), first, chatSession{Handle: "private"}, &retry)
	if err == nil || !strings.Contains(err.Error(), "teamup chat dismiss mem_x --yes --delete-native-session --expected-revision 7 --idempotency-key dismiss-k") {
		t.Fatalf("lost response error = %v", err)
	}

	// The retry passes the printed revision: no GET, and the identical body.
	retried, _ := parseChat([]string{"dismiss", "mem_x", "--yes", "--delete-native-session", "--expected-revision", "7", "--idempotency-key", "dismiss-k"})
	result, err := client.dismiss(context.Background(), retried, chatSession{Handle: "private"}, &retry)
	if err != nil || posts != 2 || bodies[0] != bodies[1] {
		t.Fatalf("retry posts=%d bodies=%q err=%v", posts, bodies, err)
	}
	if !strings.Contains(bodies[0], `"expected_revision":7`) || !strings.Contains(bodies[0], `"delete_native_session":true`) || !strings.Contains(bodies[0], `"confirm":true`) {
		t.Fatalf("dismiss body=%s", bodies[0])
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "dismiss", result, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human.String(), "dismissed: member mem_x is dismissed; dismissal dsm_x; cleanup pending (replayed") {
		t.Fatalf("dismiss output=%s", human.String())
	}
}
