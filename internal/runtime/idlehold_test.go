//go:build linux

package runtime

import (
	"testing"
	"time"
)

func TestIdleWorkerHoldStates(t *testing.T) {
	for _, state := range []string{"starting", "running_idle", "running_busy", "recovering", "stopped", "needs_you"} {
		for _, connected := range []bool{false, true} {
			t.Run(state+map[bool]string{false: "/disconnected", true: "/connected"}[connected], func(t *testing.T) {
				server, store, _, _ := newDrainTestServer(t)
				db := store.DB()
				exec := func(q string, args ...any) {
					t.Helper()
					if _, err := db.Exec(q, args...); err != nil {
						t.Fatal(err)
					}
				}
				member := "mem_00000000000000000000000001"
				exec(`INSERT INTO members(member_id,kind,display_name,status,revision,created_at_us,updated_at_us) VALUES(?,'agent','Worker','active',1,1,1)`, member)
				exec(`INSERT INTO agent_members(member_id,member_kind,connector_namespace,connector_subject_value,profile,byoc_enrolled_at_us,byoc_enrollment_revision,mail_paused,control_mode) VALUES(?,'agent','test','idlehold','worker',1,1,0,'managed')`, member)
				host := "svc_00000000000000000000000001"
				sub := any(nil)
				reportState := state
				if state == "running_idle" || state == "running_busy" {
					reportState = "running"
					sub = state[len("running_"):]
				}
				exec(`INSERT INTO worker_reports(member_id,adapter,host_id,state,sub_state,detail_json,reported_at_us) VALUES(?,'claude-stream-json',?,?,?,'{}',1)`, member, host, reportState, sub)
				exec(`INSERT INTO plugin_enablements(plugin_id,component_kind,service_id,enabled,approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us) VALUES('test.host','service',?,1,'unused',1,1,1,1)`, host)
				if connected {
					exec(`INSERT INTO plugin_service_sessions(session_id,service_id,enablement_revision,server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us) VALUES('ses_00000000000000000000000001',?,1,'runtime-drain-test','active',1,1,?)`, host, time.Now().Add(time.Hour).UnixMicro())
					exec(`INSERT INTO plugin_service_current_sessions VALUES(?,'ses_00000000000000000000000001')`, host)
				}
				waitIdleDeadline()
				holds := connected && reportState != "stopped" && reportState != "needs_you"
				if drained := server.checkIdle(); drained == holds {
					t.Fatalf("drained=%v, want holds=%v", drained, holds)
				}
				if holds {
					if snap := server.gate.Snapshot(); snap.Manual || snap.Draining {
						t.Fatalf("worker hold changed manual/drain state: %+v", snap)
					}
					exec(`UPDATE worker_reports SET state='stopped',sub_state=NULL WHERE member_id=?`, member)
					waitIdleDeadline()
					if !server.checkIdle() {
						t.Fatal("last hold removed after idle deadline but next recheck did not drain")
					}
				}
			})
		}
	}
}

func TestIdleWorkerCountFailureKeepsRoomUp(t *testing.T) {
	server, store, _, _ := newDrainTestServer(t)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	waitIdleDeadline()
	if server.checkIdle() {
		t.Fatal("unreadable worker hold count stopped the room")
	}
}
