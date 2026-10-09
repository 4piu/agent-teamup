package teamup

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestInspectCommandIsScopedAndFailClosed(t *testing.T) {
	base := `{"command":{"command_id":"cmd_observe","service_id":"svc_fixture","revision":1,"state":"outcome_unknown"}}`
	fixture, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	base = strings.Replace(base, "svc_fixture", fixture.ServiceID, 1)
	for name, body := range map[string]string{
		"correct": base, "missing": `{}`, "wrong_command": strings.Replace(base, "cmd_observe", "cmd_other", 1),
		"wrong_service":    strings.Replace(base, fixture.ServiceID, "svc_other", 1),
		"missing_revision": strings.Replace(base, `"revision":1,`, ``, 1),
		"unknown_state":    strings.Replace(base, "outcome_unknown", "future_state", 1),
	} {
		t.Run(name, func(t *testing.T) {
			client := bindingTestClient(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/service-commands/cmd_observe" {
					t.Fatalf("unexpected observation: %s %s", r.Method, r.URL.Path)
				}
				return response(200, body), nil
			})
			got, err := client.InspectCommand(context.Background(), "cmd_observe")
			if name == "correct" {
				if err != nil || got.State != "outcome_unknown" {
					t.Fatalf("observation=%+v err=%v", got, err)
				}
			} else if err == nil {
				t.Fatalf("invalid observation accepted: %s", body)
			}
		})
	}
}
