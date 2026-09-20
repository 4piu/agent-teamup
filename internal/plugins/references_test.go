package plugins

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectSQLiteReferenceCheckerFailsClosed(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	if err := os.Mkdir(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	checker := projectSQLiteReferenceChecker{projectsDirectory: projects}
	if err := os.Mkdir(filepath.Join(projects, "unexpected"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err == nil {
		t.Fatal("unrecognized project data entry was silently skipped")
	}
	if err := os.Remove(filepath.Join(projects, "unexpected")); err != nil {
		t.Fatal(err)
	}
	projectID := generatePluginTestID(t, "prj", 0x61)
	projectDirectory := filepath.Join(projects, projectID)
	if err := os.Mkdir(projectDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDirectory, projectDatabaseName), []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err == nil {
		t.Fatal("corrupt project database was silently skipped")
	}
}

func TestProjectSQLiteReferenceCheckerAllowsMissingDataRoot(t *testing.T) {
	checker := projectSQLiteReferenceChecker{projectsDirectory: filepath.Join(t.TempDir(), "missing")}
	if err := checker.CheckPluginUnreferenced(context.Background(), "fixture.service"); err != nil {
		t.Fatal(err)
	}
}
