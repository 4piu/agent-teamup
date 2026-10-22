package localroom

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
)

type wakeReportBody struct {
	ReportID string `json:"report_id"`
	WakeID   string `json:"wake_id"`
	Stage    string `json:"stage"`
	Reason   string `json:"reason"`
}

func (room *Room) ReportWake(ctx context.Context, wakeID, stage, reason string) error {
	reportID, err := identity.Generate("wrp")
	if err != nil {
		return err
	}
	body, err := json.Marshal(wakeReportBody{reportID, wakeID, stage, reason})
	if err != nil {
		return err
	}
	if stage != "received" {
		_ = room.storePendingWakeReport(body)
	}
	err = room.do(ctx, http.MethodPost, "/v1/session/wake-reports", body, nil, nil)
	if err == nil || APIErrorCode(err) == "stale_session" {
		if stage != "received" {
			_ = os.Remove(room.pendingWakeReportPath())
		}
	}
	return err
}

func (room *Room) pendingWakeReportPath() string {
	root := room.options.ProjectRoot
	if root == "" {
		root, _ = os.Getwd()
	}
	return filepath.Join(root, ".teamup", "logs", "connectors", room.Attachment().MemberID+".wake-pending.json")
}

func (room *Room) storePendingWakeReport(body []byte) error {
	path := room.pendingWakeReportPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".wake-pending-")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err = temporary.Chmod(0o600); err == nil {
		_, err = temporary.Write(body)
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (room *Room) replayPendingWakeReport(ctx context.Context) {
	path := room.pendingWakeReportPath()
	body, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var report wakeReportBody
	if json.Unmarshal(body, &report) != nil || report.ReportID == "" {
		return
	}
	err = room.do(ctx, http.MethodPost, "/v1/session/wake-reports", body, nil, nil)
	if err == nil || APIErrorCode(err) == "stale_session" {
		_ = os.Remove(path)
	}
}
