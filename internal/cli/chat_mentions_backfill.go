package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
)

const mentionsBackfillPath = "/v1/operator/mentions-backfill"

// mentionsBackfillInvocation is the complete command to retry one apply.
func mentionsBackfillInvocation(mapping string, through int64, digest, key string) string {
	return fmt.Sprintf("teamup chat mentions-backfill --mapping %s --apply --through-sequence %d --digest %s --idempotency-key %s",
		strconv.Quote(mapping), through, digest, key)
}

// mentionsBackfill runs a whole dry run, page by page, or one apply. The CLI
// never writes SQLite: both go through the core's operator route.
func (client *chatAPIClient) mentionsBackfill(ctx context.Context, options chatOptions, session chatSession, pages, retry io.Writer) (map[string]any, error) {
	path := one(options, "mapping")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the mapping file: %w", err)
	}
	var mapping []json.RawMessage
	if err := json.Unmarshal(data, &mapping); err != nil {
		return nil, fmt.Errorf("the mapping file must be a JSON array of rules: %w", err)
	}
	var through *int64
	if value := one(options, "through-sequence"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 0 {
			return nil, errors.New("--through-sequence must be a non-negative integer")
		}
		through = &parsed
	}
	if one(options, "apply") != "" {
		return client.applyMentionsBackfill(ctx, json.RawMessage(data), path, *through, one(options, "digest"), one(options, "idempotency-key"), session, retry)
	}
	return client.previewMentionsBackfill(ctx, json.RawMessage(data), through, session, pages)
}

func (client *chatAPIClient) postMentionsBackfill(ctx context.Context, body map[string]any, session chatSession, headers map[string]string) (map[string]any, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	data, _, err := client.request(ctx, http.MethodPost, mentionsBackfillPath, encoded, session.Handle, headers)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var result map[string]any
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("decode backfill response: %w", err)
	}
	return result, nil
}

// previewMentionsBackfill pages the dry run with the first page's cutoff and
// digest. When the set changes between pages it starts again from page one,
// and it reports the dry run complete only after every page succeeded.
func (client *chatAPIClient) previewMentionsBackfill(ctx context.Context, mapping json.RawMessage, through *int64, session chatSession, pages io.Writer) (map[string]any, error) {
restart:
	for {
		body := map[string]any{"mode": "dry_run", "mapping": mapping}
		if through != nil {
			body["through_sequence"] = *through
		}
		first, err := client.postMentionsBackfill(ctx, body, session, nil)
		if err != nil {
			return nil, err
		}
		items, _ := first["items"].([]any)
		writeBackfillItems(pages, items)
		for page := first; page["next_cursor"] != nil; {
			page, err = client.postMentionsBackfill(ctx, map[string]any{"mode": "dry_run", "mapping": mapping,
				"through_sequence": first["through_sequence"], "expected_digest": first["digest"], "cursor": page["next_cursor"]}, session, nil)
			var api *cliAPIError
			if errors.As(err, &api) && api.Code == "backfill_preview_changed" {
				if pages != nil {
					fmt.Fprintln(pages, "The candidates changed between pages; restarting the dry run from the first page.")
				}
				continue restart
			}
			if err != nil {
				return nil, err
			}
			more, _ := page["items"].([]any)
			writeBackfillItems(pages, more)
			items = append(items, more...)
		}
		first["items"], first["next_cursor"], first["mode"] = items, nil, "dry_run"
		return first, nil
	}
}

func (client *chatAPIClient) applyMentionsBackfill(ctx context.Context, mapping json.RawMessage, path string, through int64, digest, key string, session chatSession, retry io.Writer) (map[string]any, error) {
	if key == "" {
		var err error
		if key, err = newCLIIdempotencyKey(); err != nil {
			return nil, err
		}
	}
	invocation := mentionsBackfillInvocation(path, through, digest, key)
	if _, err := fmt.Fprintf(retry, "To retry this exact request: %s\n", invocation); err != nil {
		return nil, err
	}
	result, err := client.postMentionsBackfill(ctx, map[string]any{"mode": "apply", "mapping": mapping,
		"through_sequence": through, "expected_digest": digest}, session, map[string]string{"Idempotency-Key": key})
	if errors.Is(err, errLocalAPITransport) {
		return nil, &cliAPIError{Code: "outcome_unknown", Message: "the apply response could not be confirmed; retry with --idempotency-key " + key + ": " + invocation}
	}
	if err != nil {
		return nil, err
	}
	result["mode"] = "apply"
	return result, nil
}

// writeBackfillItems prints one page of preview items as it arrives.
func writeBackfillItems(writer io.Writer, items []any) {
	if writer == nil {
		return
	}
	for _, value := range items {
		item, _ := value.(map[string]any)
		line := fmt.Sprintf("%-10v %v seq %v [%v+%v] %q", item["kind"], item["message_id"], item["accepted_sequence"], item["start"], item["length"], item["text"])
		switch item["kind"] {
		case "candidate":
			line += fmt.Sprintf(" → %v (rule %v)", item["target_id"], item["rule_id"])
		case "ambiguous":
			competing, _ := item["competing"].([]any)
			for index, entry := range competing {
				pair, _ := entry.(map[string]any)
				separator := ", "
				if index == 0 {
					separator = " competing: "
				}
				line += fmt.Sprintf("%s%v→%v", separator, pair["rule_id"], pair["target_id"])
			}
		}
		fmt.Fprintln(writer, line)
	}
}

func writeMentionsBackfill(writer io.Writer, object map[string]any) error {
	if object["mode"] == "apply" {
		_, err := fmt.Fprintf(writer, "Applied %v mentions in %v messages (through sequence %v, digest %v).\n",
			object["applied_spans"], object["changed_messages"], object["through_sequence"], object["digest"])
		return err
	}
	totals, _ := object["totals"].(map[string]any)
	_, err := fmt.Fprintf(writer, "Dry run complete: %v candidates, %v unmatched, %v ambiguous, through sequence %v.\nDigest to quote for approval: %v\n",
		totals["candidates"], totals["unmatched"], totals["ambiguous"], object["through_sequence"], object["digest"])
	return err
}
