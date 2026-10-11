package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

func largeMessageFixture(t *testing.T) (*apiFixture, string, string, string) {
	t.Helper()
	store, err := storage.Open(apiTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("instance-http-large", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	limits := settings.Defaults()
	limits.MaxMessageBytes, limits.MaxToolResultBytes = 1<<20, 16<<20
	repo, err := chat.New(context.Background(), store, manager, chat.Config{Settings: &limits})
	if err != nil {
		t.Fatal(err)
	}
	boot, err := repo.BootstrapProject(context.Background(), "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(Config{Repository: repo})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.Register(mux)
	f := &apiFixture{t: t, handler: mux, store: store, repo: repo, server: server}
	handle, human := bootstrapOperator(t, f, true)
	return f, handle, human, boot.Global.ID
}

func TestConfiguredMessageAboveOldBodyBoundIsAdmitted(t *testing.T) {
	f, handle, human, channel := largeMessageFixture(t)
	body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":%q}}`, channel, human, strings.Repeat("x", 300<<10))
	result := f.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": "review-large"})
	if result.Code != http.StatusCreated {
		t.Fatalf("allowed 300KiB message rejected: %d %s", result.Code, result.Body.String())
	}
}

func TestConfiguredMessageAboveOldTextBoundMatchesOpenAPI(t *testing.T) {
	f, handle, human, channel := largeMessageFixture(t)
	body := fmt.Sprintf(`{"channel_id":%q,"recipient_member_ids":[%q],"content":{"format":"text/plain","text":%q}}`, channel, human, strings.Repeat("x", 70<<10))
	result := f.request(http.MethodPost, "/v1/messages", body, handle, map[string]string{"Idempotency-Key": "review-schema"})
	if result.Code != http.StatusCreated {
		t.Fatalf("admission: %d %s", result.Code, result.Body.String())
	}
	var receipt map[string]any
	if err := json.Unmarshal(result.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if err := compileContractSchema(t, "/components/schemas/MessageAdmissionResponse").Validate(receipt); err != nil {
		t.Fatalf("accepted message violates public schema: %v", err)
	}
}
