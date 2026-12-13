package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPendingTurnOnReusesRevisionAfterFailure(t *testing.T) {
	for _, test := range []struct {
		name        string
		failRemoval bool
	}{
		{name: "unconfirmed enable"},
		{name: "failed removal", failRemoval: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			testPendingTurnOnRetry(t, test.failRemoval)
		})
	}
}

func testPendingTurnOnRetry(t *testing.T, failRemoval bool) {
	t.Helper()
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

	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	lockDir, err := localruntime.ProjectLockDirectory(root, binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(lockDir, "toolchain.lock")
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
				if !failRemoval {
					return nil, errors.New("enable response lost")
				}
				if err := os.Remove(lockPath); err != nil {
					t.Fatal(err)
				}
				if err := project.CreatePrivateDirectory(lockPath); err != nil {
					t.Fatal(err)
				}
				return chatTestResponse(`{"changed":true}`), nil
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
	_, applied, err := client.applyPendingTurnOn(ctx, operator, root, id, pending()[id])
	if err == nil || applied {
		t.Fatalf("pending turn-on failure: applied=%t, err=%v", applied, err)
	}
	if failRemoval {
		var fileErr *toolchain.PendingTurnOnFileError
		if !errors.As(err, &fileErr) {
			t.Fatalf("failed removal error = %v", err)
		}
		if err := os.Remove(lockPath); err != nil {
			t.Fatal(err)
		}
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
