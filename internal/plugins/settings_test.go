package plugins

import (
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
)

func TestProjectRepositorySettingsAreValidatedAndCopied(t *testing.T) {
	f := newProjectRepositoryFixture(t)
	if f.repository.Settings() != settings.Defaults() {
		t.Fatal("missing default settings")
	}
	selected := settings.Defaults()
	selected.OperationQueueCapacity = 2
	repo, err := NewProjectRepository(f.store, f.registry, f.repository.serverInstanceID, ProjectRepositoryConfig{Settings: &selected})
	if err != nil {
		t.Fatal(err)
	}
	want := selected
	selected.OperationQueueCapacity = 3
	got := repo.Settings()
	got.JobsRunningPerOwner = 1
	if repo.Settings() != want {
		t.Fatal("repository settings alias mutable caller/reader memory")
	}
	invalid := settings.Defaults()
	invalid.OperationQueueCapacity = 0
	if repo, err := NewProjectRepository(f.store, f.registry, f.repository.serverInstanceID, ProjectRepositoryConfig{Settings: &invalid}); err == nil || repo != nil {
		t.Fatalf("invalid settings accepted: %v", err)
	}
}
