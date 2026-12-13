package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPendingTurnOnReusesRevisionAfterUnconfirmedEnable(t *testing.T) {
	root := t.TempDir()
	withCLIPluginProject(t, root)
	const id = "fixture.service"
	digest := strings.Repeat("a", 64)
	if err := toolchain.UpdatePluginSelection(root, id, func(document *toolchain.Document) error {
		document.Plugins[id] = toolchain.Plugin{
			Source: "local", SourceRef: root, Version: "1.0.0", Revision: 1,
			Manifest:       path.Join(".teamup", "programs", "plugins", id, "1.0.0", digest, "manifest.json"),
			ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest,
		}
		document.PluginRevisions[id] = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	reads, writes := 0, 0
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(req *http.Request) (*http.Response, error) {
		switch req.Method {
		case http.MethodGet:
			reads++
			return chatTestResponse(`{"plugin":{"enablement_revision":7}}`), nil
		case http.MethodPut:
			writes++
			var request struct {
				ExpectedRevision int64 `json:"expected_revision"`
			}
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil || request.ExpectedRevision != 7 {
				t.Fatalf("enable request = %+v, %v", request, err)
			}
			if writes == 1 {
				return nil, errors.New("enable response lost")
			}
			response := chatTestResponse(`{"error":{"code":"revision_conflict","message":"plugin enablement revision is stale"}}`)
			response.StatusCode = http.StatusConflict
			return response, nil
		default:
			t.Fatalf("unexpected request %s", req.Method)
			return nil, nil
		}
	})}}

	pending := func() map[string]toolchain.PendingTurnOn {
		t.Helper()
		records, err := toolchain.PendingTurnOns(root)
		if err != nil {
			t.Fatal(err)
		}
		return records
	}
	ctx := t.Context()
	operator := chatSession{Handle: "fixture-operator"}
	if _, applied, err := client.applyPendingTurnOn(ctx, operator, root, id, pending()[id]); err == nil || applied {
		t.Fatalf("unconfirmed enable: applied=%t, err=%v", applied, err)
	}
	record := pending()[id]
	if record.ExpectedRevision == nil || *record.ExpectedRevision != 7 {
		t.Fatalf("pending enable lost the requested revision: %+v", record)
	}
	if _, applied, err := client.applyPendingTurnOn(ctx, operator, root, id, record); err != nil || applied {
		t.Fatalf("stale enable: applied=%t, err=%v", applied, err)
	}
	if len(pending()) != 0 || reads != 1 || writes != 2 {
		t.Fatalf("stale enable should clear the record without getting a fresh revision: reads=%d, writes=%d", reads, writes)
	}
}
