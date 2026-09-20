package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/identity"
)

func TestNonGitNestedDiscoveryMoveAndSymlinkStart(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	root := filepath.Join(base, "project")
	nested := filepath.Join(root, "a", "b")
	mustMkdirAll(t, nested)

	initialized, err := Init(ctx, root)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	discovered, err := Discover(ctx, nested)
	if err != nil {
		t.Fatalf("Discover nested: %v", err)
	}
	assertSameProject(t, discovered, initialized)

	link := filepath.Join(base, "nested-link")
	if err := os.Symlink(nested, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	throughLink, err := Discover(ctx, link)
	if err != nil {
		t.Fatalf("Discover symlink: %v", err)
	}
	assertSameProject(t, throughLink, initialized)

	moved := filepath.Join(base, "moved-project")
	if err := os.Rename(root, moved); err != nil {
		t.Fatalf("move project: %v", err)
	}
	afterMove, err := Discover(ctx, filepath.Join(moved, "a", "b"))
	if err != nil {
		t.Fatalf("Discover moved project: %v", err)
	}
	if afterMove.Binding.ProjectID != initialized.Binding.ProjectID {
		t.Fatalf("moved project ID = %q, want %q", afterMove.Binding.ProjectID, initialized.Binding.ProjectID)
	}
	wantRoot, err := canonicalExistingDirectory(moved)
	if err != nil {
		t.Fatal(err)
	}
	if afterMove.Root != wantRoot {
		t.Fatalf("moved root = %q, want %q", afterMove.Root, wantRoot)
	}
}

func TestDiscoveryChoosesMostSpecificBinding(t *testing.T) {
	ctx := context.Background()
	outer := filepath.Join(t.TempDir(), "outer")
	inner := filepath.Join(outer, "inner")
	deep := filepath.Join(inner, "deep")
	mustMkdirAll(t, deep)

	outerProject, err := Init(ctx, outer)
	if err != nil {
		t.Fatal(err)
	}
	innerProject, err := Init(ctx, inner)
	if err != nil {
		t.Fatal(err)
	}
	if outerProject.Binding.ProjectID == innerProject.Binding.ProjectID {
		t.Fatal("independent nested bindings unexpectedly share an ID")
	}

	got, err := Discover(ctx, deep)
	if err != nil {
		t.Fatal(err)
	}
	assertSameProject(t, got, innerProject)
}

func TestInitIsIdempotentAndUsesPrivatePermissions(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "project")
	mustMkdirAll(t, root)

	first, err := Init(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Init(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	assertSameProject(t, second, first)

	directoryInfo, err := os.Stat(filepath.Dir(first.BindingPath))
	if err != nil {
		t.Fatal(err)
	}
	if got := directoryInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("binding directory mode = %#o, want 0700", got)
	}
	fileInfo, err := os.Stat(first.BindingPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("binding file mode = %#o, want 0600", got)
	}
}

func TestConcurrentInitConvergesOnWinner(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "project")
	mustMkdirAll(t, root)

	const callers = 32
	start := make(chan struct{})
	results := make(chan Project, callers)
	errorsFound := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			project, err := Init(ctx, root)
			if err != nil {
				errorsFound <- err
				return
			}
			results <- project
		}()
	}
	close(start)
	group.Wait()
	close(results)
	close(errorsFound)

	for err := range errorsFound {
		t.Errorf("concurrent Init: %v", err)
	}
	var winner string
	for project := range results {
		if winner == "" {
			winner = project.Binding.ProjectID
		}
		if project.Binding.ProjectID != winner {
			t.Errorf("concurrent ID = %q, winner %q", project.Binding.ProjectID, winner)
		}
	}
	if winner == "" {
		t.Fatal("no successful concurrent Init result")
	}

	discovered, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if discovered.Binding.ProjectID != winner {
		t.Fatalf("published ID = %q, winner %q", discovered.Binding.ProjectID, winner)
	}
	temporaryMatches, err := filepath.Glob(filepath.Join(root, ".teamup", ".project.json.tmp-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(temporaryMatches) != 0 {
		t.Fatalf("temporary files remain: %v", temporaryMatches)
	}
}

func TestStrictBindingFailuresAreTypedInvalid(t *testing.T) {
	projectID := deterministicProjectID(t, 0x11)
	tests := []struct {
		name string
		data string
	}{
		{name: "unknown", data: fmt.Sprintf(`{"format_version":1,"project_id":%q,"extra":true}`, projectID)},
		{name: "duplicate", data: fmt.Sprintf(`{"format_version":1,"project_id":%q,"project_id":%q}`, projectID, projectID)},
		{name: "trailing", data: fmt.Sprintf(`{"format_version":1,"project_id":%q} {}`, projectID)},
		{name: "missing", data: `{"format_version":1}`},
		{name: "bad id", data: `{"format_version":1,"project_id":"prj_invalid"}`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "project")
			bindingPath := filepath.Join(root, ".teamup", "project.json")
			writeRawBinding(t, bindingPath, []byte(test.data))

			_, err := Discover(context.Background(), root)
			var invalid *InvalidError
			if !errors.As(err, &invalid) {
				t.Fatalf("Discover error = %T %v, want *InvalidError", err, err)
			}
		})
	}
}

func TestDecodeBindingRejectsOversizedInput(t *testing.T) {
	projectID := deterministicProjectID(t, 0x12)
	data := fmt.Sprintf(`{"format_version":1,"project_id":%q}`, projectID) +
		string(bytes.Repeat([]byte{' '}, maxBindingBytes))
	if _, err := DecodeBinding(bytes.NewBufferString(data)); err == nil {
		t.Fatal("DecodeBinding accepted oversized input")
	}
}

func TestSymlinkBindingIsRejected(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	teamupDirectory := filepath.Join(root, ".teamup")
	mustMkdirAll(t, teamupDirectory)
	realBinding := filepath.Join(root, "real-binding.json")
	writeBinding(t, realBinding, Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x22)})
	if err := os.Symlink(realBinding, filepath.Join(teamupDirectory, "project.json")); err != nil {
		t.Fatal(err)
	}

	_, err := Discover(context.Background(), root)
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("Discover error = %T %v, want *InvalidError", err, err)
	}
}

func TestBindingWithGroupOrOtherAccessIsRejected(t *testing.T) {
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620, 0o602} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "project")
			bindingPath := filepath.Join(root, ".teamup", "project.json")
			writeBinding(t, bindingPath, Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x24)})
			if err := os.Chmod(bindingPath, mode); err != nil {
				t.Fatal(err)
			}

			_, err := Discover(context.Background(), root)
			var invalid *InvalidError
			if !errors.As(err, &invalid) {
				t.Fatalf("Discover error = %T %v, want *InvalidError", err, err)
			}
		})
	}
}

func TestNotFoundIsTyped(t *testing.T) {
	root := t.TempDir()
	_, err := Discover(context.Background(), root)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("Discover error = %T %v, want *NotFoundError", err, err)
	}
}

func TestGitFailureClassificationIsFailClosed(t *testing.T) {
	if !isNotGitRepository([]byte("fatal: not a git repository (or any of the parent directories): .git\n")) {
		t.Fatal("explicit not-a-repository diagnostic was not classified as absent")
	}
	for _, stderr := range []string{
		"fatal: detected dubious ownership in repository",
		"fatal: unsafe repository",
		"fatal: cannot open .git/FETCH_HEAD: Permission denied",
	} {
		if isNotGitRepository([]byte(stderr)) {
			t.Fatalf("genuine Git failure %q was classified as absent", stderr)
		}
	}
}

func TestGitIndependentCloneDoesNotInheritBinding(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	base := t.TempDir()
	source := filepath.Join(base, "source")
	initGitRepository(t, source)

	sourceProject, err := Init(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(base, "clone")
	runGit(t, base, "clone", "--quiet", source, clone)

	_, err = Discover(ctx, clone)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("clone Discover error = %T %v, want *NotFoundError", err, err)
	}
	cloneProject, err := Init(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	if cloneProject.Binding.ProjectID == sourceProject.Binding.ProjectID {
		t.Fatal("independent clone inherited source project identity")
	}
}

func TestGitLinkedWorktreesShareBinding(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	base := t.TempDir()
	repository := filepath.Join(base, "repository")
	initGitRepository(t, repository)

	mainProject, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(base, "linked")
	runGit(t, repository, "worktree", "add", "--quiet", "-b", "teamup-linked", linked)
	nested := filepath.Join(linked, "nested")
	mustMkdirAll(t, nested)

	linkedProject, err := Discover(ctx, nested)
	if err != nil {
		t.Fatal(err)
	}
	if linkedProject.Binding.ProjectID != mainProject.Binding.ProjectID {
		t.Fatalf("linked ID = %q, main ID %q", linkedProject.Binding.ProjectID, mainProject.Binding.ProjectID)
	}
	if linkedProject.BindingPath != mainProject.BindingPath {
		t.Fatalf("linked binding = %q, main binding %q", linkedProject.BindingPath, mainProject.BindingPath)
	}
	wantLinkedRoot, err := canonicalExistingDirectory(linked)
	if err != nil {
		t.Fatal(err)
	}
	if linkedProject.Root != wantLinkedRoot {
		t.Fatalf("linked root = %q, want %q", linkedProject.Root, wantLinkedRoot)
	}
}

func TestEqualScopeGitAndFilesystemConflict(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repository := filepath.Join(t.TempDir(), "repository")
	initGitRepository(t, repository)

	gitProject, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	filesystemPath := filepath.Join(repository, ".teamup", "project.json")
	other := Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x33)}
	if other.ProjectID == gitProject.Binding.ProjectID {
		t.Fatal("test generated duplicate IDs")
	}
	writeBinding(t, filesystemPath, other)

	_, err = Discover(ctx, repository)
	var conflict *ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("Discover error = %T %v, want *ConflictError", err, err)
	}
}

func TestEqualScopeMatchingBindingsPreferGit(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repository := filepath.Join(t.TempDir(), "repository")
	initGitRepository(t, repository)

	gitProject, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	writeBinding(t, filepath.Join(repository, ".teamup", "project.json"), gitProject.Binding)

	got, err := Discover(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindGit || got.BindingPath != gitProject.BindingPath {
		t.Fatalf("matching equal-scope result = %#v, want Git binding", got)
	}
}

func assertSameProject(t *testing.T, got, want Project) {
	t.Helper()
	if got.Binding.ProjectID != want.Binding.ProjectID || got.Root != want.Root || got.BindingPath != want.BindingPath {
		t.Fatalf("project = %#v, want %#v", got, want)
	}
}

func deterministicProjectID(t *testing.T, value byte) string {
	t.Helper()
	id, err := identity.GenerateFrom("prj", bytes.NewReader(bytes.Repeat([]byte{value}, 16)))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func writeBinding(t *testing.T, path string, binding Binding) {
	t.Helper()
	data, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	writeRawBinding(t, path, append(data, '\n'))
}

func writeRawBinding(t *testing.T, path string, data []byte) {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

func initGitRepository(t *testing.T, path string) {
	t.Helper()
	mustMkdirAll(t, path)
	runGit(t, path, "init", "--quiet")
	runGit(t, path, "config", "user.name", "Teamup Test")
	runGit(t, path, "config", "user.email", "teamup@example.invalid")
	if err := os.WriteFile(filepath.Join(path, "README"), []byte("fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, path, "add", "README")
	runGit(t, path, "commit", "--quiet", "-m", "fixture")
}

func runGit(t *testing.T, directory string, arguments ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", directory}, arguments...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", arguments, err, output)
	}
}
