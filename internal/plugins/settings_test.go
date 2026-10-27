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
	selected.ExcerptBytes = 2000
	repo, err := NewProjectRepository(f.store, f.registry, f.repository.serverInstanceID, ProjectRepositoryConfig{Settings: &selected})
	if err != nil {
		t.Fatal(err)
	}
	want := selected
	selected.ExcerptBytes = 3000
	got := repo.Settings()
	got.ExcerptBytes = 1
	if repo.Settings() != want {
		t.Fatal("repository settings alias mutable caller/reader memory")
	}
	invalid := settings.Defaults()
	invalid.ExcerptBytes = 0
	if repo, err := NewProjectRepository(f.store, f.registry, f.repository.serverInstanceID, ProjectRepositoryConfig{Settings: &invalid}); err == nil || repo != nil {
		t.Fatalf("invalid settings accepted: %v", err)
	}
}
