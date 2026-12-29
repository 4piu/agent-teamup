package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestHostFolderAndWorkerAdapterRoundTrip(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	for _, folder := range []string{"/first/project", "/second/project"} {
		body := `{"adapters":[],"default_folder":"` + folder + `"}`
		response := f.request(http.MethodPut, "/v1/hosts/self", body, host, nil)
		if response.Code != 204 {
			t.Fatalf("host report: %d %s", response.Code, response.Body)
		}
		response = f.request(http.MethodGet, "/v1/hosts", "", operator, nil)
		if response.Code != 200 || !strings.Contains(response.Body.String(), `"default_folder":"`+folder+`"`) {
			t.Fatalf("host projection: %d %s", response.Code, response.Body)
		}
		var stored string
		if err := f.store.DB().QueryRow(`SELECT default_folder FROM host_reports WHERE host_id=?`, directory.info.ServiceID).Scan(&stored); err != nil || stored != folder {
			t.Fatalf("stored folder = %q, %v", stored, err)
		}
	}
	body := `{"adapter":"claude-stream-json","app_process":{"pid":123,"started":"456"},"background_tasks":0,"state":"running","sub_state":"idle","reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`
	response := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, body, host, nil)
	if response.Code != 204 {
		t.Fatalf("worker report: %d %s", response.Code, response.Body)
	}
	response = f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"adapter":"claude-stream-json"`) {
		t.Fatalf("worker projection: %d %s", response.Code, response.Body)
	}
	var stored, detail string
	if err := f.store.DB().QueryRow(`SELECT adapter,detail_json FROM worker_reports WHERE member_id=?`, created.MemberID).Scan(&stored, &detail); err != nil || stored != "claude-stream-json" {
		t.Fatalf("stored adapter = %q, %v", stored, err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(detail), &keys); err != nil || len(keys) != 9 || string(keys["app_process"]) != `{"pid":123,"started":"456"}` || string(keys["autocompact"]) != "null" || keys["adapter"] != nil {
		t.Fatalf("report detail keys = %s, %v", detail, err)
	}

	processes, err := f.repo.ManagedProcesses(t.Context())
	if err != nil || len(processes) != 1 || processes[0].MemberID != created.MemberID || processes[0].Process.PID != 123 || processes[0].Process.Started != 456 {
		t.Fatalf("private process identity: %+v, %v", processes, err)
	}
	if strings.Contains(response.Body.String(), `"app_process"`) {
		t.Fatal("member projection exposes the worker process")
	}
}

func TestCommandReadIsMemberQualifiedAndSurvivesDismissal(t *testing.T) {
	f := newAPIFixture(t, nil)
	_, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	path := "/v1/workers/" + created.MemberID + "/commands/" + created.Command.CommandID
	response := f.request(http.MethodGet, path, "", operator, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), created.Command.CommandID) {
		t.Fatalf("command read: %d %s", response.Code, response.Body)
	}
	for _, missing := range []string{
		"/v1/workers/" + created.MemberID + "/commands/cmd_00000000000000000000000000",
		"/v1/workers/mem_00000000000000000000000000/commands/" + created.Command.CommandID,
	} {
		response = f.request(http.MethodGet, missing, "", operator, nil)
		if response.Code != 404 || strings.TrimSpace(response.Body.String()) != `{"error":{"code":"not_found","message":"No such command."}}` {
			t.Fatalf("qualified missing command: %d %s", response.Code, response.Body)
		}
	}
	response = f.request(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", `{"kind":"remove","args":{"conversation":"keep"},"idempotency_key":"remove-r12a"}`, operator, nil)
	if response.Code != 201 {
		t.Fatalf("dismissal: %d %s", response.Code, response.Body)
	}
	response = f.request(http.MethodGet, path, "", operator, nil)
	if response.Code != 200 || !strings.Contains(response.Body.String(), created.Command.CommandID) {
		t.Fatalf("dismissed worker command: %d %s", response.Code, response.Body)
	}
	for _, suffix := range []string{"?unknown=1", "/bad"} {
		response = f.request(http.MethodGet, path+suffix, "", operator, nil)
		if response.Code == 200 {
			t.Fatalf("invalid command route accepted: %s", suffix)
		}
	}
}
