package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// dismissInvocation is the complete reproducible command for one dismissal
// request. A retry must repeat all of it: the revision is part of the
// request's fingerprint, and the first dismissal changes the member's
// revision, so a retry that refreshed it would conflict.
func dismissInvocation(memberID string, revision int64, deleteNative bool, key string) string {
	native := ""
	if deleteNative {
		native = " --delete-native-session"
	}
	return fmt.Sprintf("teamup chat dismiss %s --yes%s --expected-revision %d --idempotency-key %s", memberID, native, revision, key)
}

// dismiss finally dismisses a member. A first run reads the current revision;
// with --expected-revision it never refreshes it. The full invocation is
// printed to retry before the request is sent.
func (client *chatAPIClient) dismiss(ctx context.Context, options chatOptions, session chatSession, retry io.Writer) (map[string]any, error) {
	memberID := options.args[0]
	var revision int64
	if value := one(options, "expected-revision"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 1 {
			return nil, errors.New("--expected-revision must be a positive integer")
		}
		revision = parsed
	} else {
		member, err := client.getObject(ctx, "/v1/members/"+url.PathEscape(memberID), session.Handle)
		if err != nil {
			return nil, err
		}
		number, ok := member["revision"].(json.Number)
		if !ok {
			return nil, errors.New("member response has no revision")
		}
		if revision, err = number.Int64(); err != nil {
			return nil, fmt.Errorf("member revision: %w", err)
		}
	}
	key := one(options, "idempotency-key")
	if key == "" {
		var err error
		if key, err = newCLIIdempotencyKey(); err != nil {
			return nil, err
		}
	}
	deleteNative := one(options, "delete-native-session") != ""
	invocation := dismissInvocation(memberID, revision, deleteNative, key)
	if _, err := fmt.Fprintf(retry, "To retry this exact request: %s\n", invocation); err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{
		"expected_revision": revision, "confirm": true,
		"options": map[string]bool{"delete_native_session": deleteNative}, "idempotency_key": key,
	})
	if err != nil {
		return nil, err
	}
	data, _, err := client.request(ctx, http.MethodPost, "/v1/members/"+url.PathEscape(memberID)+":dismiss", body, session.Handle, nil)
	if errors.Is(err, errLocalAPITransport) {
		return nil, &cliAPIError{Code: "outcome_unknown", Message: "dismiss response could not be confirmed; inspect the member or retry the identical request: " + invocation}
	}
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var result map[string]any
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("decode dismissal: %w", err)
	}
	return result, nil
}
