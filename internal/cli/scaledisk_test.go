package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/diskusage"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/projectbackup"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineDiagnosticsAttachmentWarningAndInvalidSettings(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(root, ".teamup/data/attachments")
	os.MkdirAll(directory, 0700)
	file, err := os.Create(filepath.Join(directory, "sparse"))
	if err != nil {
		t.Fatal(err)
	}
	file.Truncate(6 << 30)
	file.Close()
	os.MkdirAll(filepath.Join(root, ".teamup/config"), 0700)
	os.WriteFile(filepath.Join(root, ".teamup/config/settings.json"), []byte(`{"attachments_warn_bytes":0}`), 0600)
	report, detected := collectDiagnostics(context.Background(), root)
	if !detected {
		t.Fatal("project not detected")
	}
	value, ok := report.Storage.(diskusage.Storage)
	if !ok || value.AttachmentsBytes != 6<<30 || value.AttachmentsWarnBytes != 5<<30 {
		t.Fatal(report.Storage)
	}
	var output bytes.Buffer
	if err := writeDiagnostics(&output, report, false); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	projectLine := strings.Index(text, "Project:")
	notice := strings.Index(text, "Attachments use 6 GB. Nothing is removed automatically.")
	disk := strings.Index(text, "Disk: database ")
	if projectLine < 0 || notice < projectLine || disk < notice || !strings.Contains(text[disk:], ", attachments 6 GB, logs ") {
		t.Fatal(text)
	}
	output.Reset()
	writeDiagnostics(&output, report, true)
	var doc map[string]any
	json.Unmarshal(output.Bytes(), &doc)
	storage, ok := doc["storage"].(map[string]any)
	if !ok || storage["parts"] == nil {
		t.Fatal(output.String())
	}
}
func TestBackupRequestDistinguishesDefaultAndExplicit(t *testing.T) {
	if len(backupRequestBody("")) != 0 || backupRequestBody("/chosen")["target"] != "/chosen" {
		t.Fatal("backup intent lost")
	}
}

func TestBackupResultOutputOrderAndExitCodes(t *testing.T) {
	const dir = "/backups"
	path := filepath.FromSlash(dir + "/new")
	removed := filepath.FromSlash(dir + "/old")
	locked := filepath.FromSlash(dir + "/locked")

	for _, tc := range []struct {
		name   string
		result projectbackup.Result
		code   int
		want   string
	}{
		{"complete", projectbackup.Result{Path: path}, ExitOK, "Backed up to " + path + ".\n"},
		{"unreadable previous", projectbackup.Result{Path: path, PreviousError: "Couldn't read /default: permission denied. Every attachment was copied in full.", CopiedAttachments: 9}, ExitOK, "Backed up to " + path + ".\nCouldn't read /default: permission denied. Every attachment was copied in full.\n"},
		{"maintenance failure", projectbackup.Result{Path: path, CopiedAttachments: 2, Removed: []string{removed}, RemoveFailed: []projectbackup.RemovalFailure{{Path: locked, Reason: "permission denied"}}}, ExitFailure,
			"Backed up to " + path + ".\nCopied 2 attachment(s) in full because they couldn't be linked to the previous backup.\nRemoved 1 older backup(s) from " + filepath.FromSlash(dir) + ".\nCouldn't remove older backup " + locked + ": permission denied.\n"},
		{"missing", projectbackup.Result{Path: path, Missing: []string{"att_missing"}}, ExitFailure, "Backed up to " + path + ", but 1 attachment(s) were already missing from the room: att_missing.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := writeBackupResult(&out, tc.result)
			if code != tc.code || out.String() != tc.want {
				t.Fatalf("code=%d output=%q; want %d %q", code, out.String(), tc.code, tc.want)
			}
		})
	}
}
