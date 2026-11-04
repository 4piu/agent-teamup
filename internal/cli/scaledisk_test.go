package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/diskusage"
	"github.com/4piu/agent-teamup/internal/project"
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
	if projectLine < 0 || notice < projectLine {
		t.Fatal(text)
	}
	output.Reset()
	writeDiagnostics(&output, report, true)
	var doc map[string]any
	json.Unmarshal(output.Bytes(), &doc)
	if doc["storage"] == nil {
		t.Fatal(output.String())
	}
}
func TestBackupRequestDistinguishesDefaultAndExplicit(t *testing.T) {
	if len(backupRequestBody("")) != 0 || backupRequestBody("/chosen")["target"] != "/chosen" {
		t.Fatal("backup intent lost")
	}
}
