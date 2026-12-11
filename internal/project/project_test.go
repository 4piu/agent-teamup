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

	"github.com/4piu/agent-teamup/testenv"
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

func TestInitUsesExactSelectedNonGitDirectory(t *testing.T) {
	ctx := context.Background()
	outer := filepath.Join(unboundTempDir(t), "outer")
	selected := filepath.Join(outer, "nested")
	mustMkdirAll(t, selected)

	initialized, err := Init(ctx, selected)
	if err != nil {
		t.Fatal(err)
	}
	if initialized.Root != selected {
		t.Fatalf("root = %q, want %q", initialized.Root, selected)
	}
	if initialized.BindingPath != filepath.Join(selected, ".teamup", "project.json") {
		t.Fatalf("binding path = %q, want binding under selected directory", initialized.BindingPath)
	}
	if _, err := os.Lstat(filepath.Join(outer, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("outer .teamup exists or cannot be inspected: %v", err)
	}
	_, err = Discover(ctx, outer)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("outer discovery = %v, want not found", err)
	}
	got, err := Discover(ctx, selected)
	if err != nil {
		t.Fatal(err)
	}
	assertSameProject(t, got, initialized)
}

func TestInitResolvesSelectedDirectorySymlink(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	real := filepath.Join(base, "real")
	mustMkdirAll(t, real)
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	initialized, err := Init(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	if initialized.Root != real || initialized.BindingPath != filepath.Join(real, ".teamup", "project.json") {
		t.Fatalf("project = %#v, want canonical selected directory %q", initialized, real)
	}
	throughReal, err := Discover(ctx, real)
	if err != nil {
		t.Fatal(err)
	}
	assertSameProject(t, throughReal, initialized)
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

	testenv.AssertPrivateFixture(t, filepath.Dir(first.BindingPath), os.ModeDir|0o700)
	testenv.AssertPrivateFixture(t, first.BindingPath, 0o600)
	ignore, err := os.ReadFile(filepath.Join(root, ".teamup", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(ignore); got != projectIgnoreContents {
		t.Fatalf("project ignore = %q, want %q", got, projectIgnoreContents)
	}
}

func TestInitPreservesExistingProjectIgnore(t *testing.T) {
	root := filepath.Join(t.TempDir(), "project")
	makePrivateDirectory(t, filepath.Join(root, ".teamup"))
	ignorePath := filepath.Join(root, ".teamup", ".gitignore")
	const custom = "*\n!.gitignore\n"
	if err := os.WriteFile(ignorePath, []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(ignorePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != custom {
		t.Fatalf("project ignore = %q, want preserved %q", got, custom)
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
	makePrivateDirectory(t, root)
	makePrivateDirectory(t, teamupDirectory)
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
			testenv.MakeFixtureAccessible(t, bindingPath, mode)

			_, err := Discover(context.Background(), root)
			var invalid *InvalidError
			if !errors.As(err, &invalid) {
				t.Fatalf("Discover error = %T %v, want *InvalidError", err, err)
			}
		})
	}
}

func TestNotFoundIsTyped(t *testing.T) {
	root := unboundTempDir(t)
	_, err := Discover(context.Background(), root)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("Discover error = %T %v, want *NotFoundError", err, err)
	}
}

func TestGitIndependentCloneDoesNotInheritBinding(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	base := unboundTempDir(t)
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

func TestGitInitUsesSelectedNestedDirectory(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repository := filepath.Join(t.TempDir(), "repository")
	initGitRepository(t, repository)
	nested := filepath.Join(repository, "nested")
	mustMkdirAll(t, nested)

	project, err := Init(ctx, nested)
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(nested, ".teamup", "project.json")
	if project.BindingPath != wantPath {
		t.Fatalf("binding path = %q, want %q", project.BindingPath, wantPath)
	}
	if project.Root != nested {
		t.Fatalf("root = %q, want %q", project.Root, nested)
	}
	if _, err := os.Lstat(filepath.Join(repository, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("repository-root .teamup exists or cannot be inspected: %v", err)
	}
	command := exec.Command("git", "-C", repository, "status", "--porcelain", "--untracked-files=all")
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(output) != 0 {
		t.Fatalf("Teamup project directory appears in Git status:\n%s", output)
	}
}

func TestGitLinkedWorktreesUseIndependentBindings(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	base := unboundTempDir(t)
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

	_, err = Discover(ctx, nested)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("linked Discover error = %T %v, want *NotFoundError", err, err)
	}
	linkedProject, err := Init(ctx, nested)
	if err != nil {
		t.Fatal(err)
	}
	if linkedProject.Binding.ProjectID == mainProject.Binding.ProjectID {
		t.Fatalf("linked ID = %q, unexpectedly matches main ID", linkedProject.Binding.ProjectID)
	}
	wantLinkedPath := filepath.Join(nested, ".teamup", "project.json")
	if linkedProject.BindingPath != wantLinkedPath {
		t.Fatalf("linked binding = %q, want %q", linkedProject.BindingPath, wantLinkedPath)
	}
	wantLinkedRoot, err := canonicalExistingDirectory(nested)
	if err != nil {
		t.Fatal(err)
	}
	if linkedProject.Root != wantLinkedRoot {
		t.Fatalf("linked root = %q, want %q", linkedProject.Root, wantLinkedRoot)
	}
}

func TestGitLegacyBindingIsIgnored(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repository := filepath.Join(t.TempDir(), "repository")
	initGitRepository(t, repository)

	legacyPath := filepath.Join(repository, ".git", "teamup", "project.json")
	legacy := Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x33)}
	writeBinding(t, legacyPath, legacy)

	got, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if got.Binding.ProjectID == legacy.ProjectID {
		t.Fatalf("legacy ID was reused: %q", got.Binding.ProjectID)
	}
	if got.BindingPath != filepath.Join(repository, ".teamup", "project.json") {
		t.Fatalf("project binding path = %q", got.BindingPath)
	}
	if _, err := ReadBinding(legacyPath); err != nil {
		t.Fatalf("legacy binding was touched: %v", err)
	}
}

func TestLinkedWorktreeDoesNotClaimLegacySharedBinding(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	base := t.TempDir()
	repository := filepath.Join(base, "repository")
	initGitRepository(t, repository)
	legacyPath := filepath.Join(repository, ".git", "teamup", "project.json")
	legacy := Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x3a)}
	writeBinding(t, legacyPath, legacy)

	linked := filepath.Join(base, "linked")
	runGit(t, repository, "worktree", "add", "--quiet", "-b", "teamup-legacy-linked", linked)
	linkedProject, err := Init(ctx, linked)
	if err != nil {
		t.Fatal(err)
	}
	if linkedProject.Binding.ProjectID == legacy.ProjectID {
		t.Fatal("linked worktree claimed the formerly shared project identity")
	}
	if _, err := ReadBinding(legacyPath); err != nil {
		t.Fatalf("legacy binding was removed by linked initialization: %v", err)
	}

	primaryProject, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if primaryProject.Binding.ProjectID == legacy.ProjectID {
		t.Fatalf("primary ID reused legacy %q", primaryProject.Binding.ProjectID)
	}
	if _, err := ReadBinding(legacyPath); err != nil {
		t.Fatalf("legacy binding was touched: %v", err)
	}
}

func TestGitProjectBindingWinsOverLegacyLocation(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repository := filepath.Join(t.TempDir(), "repository")
	initGitRepository(t, repository)

	canonicalPath := filepath.Join(repository, ".teamup", "project.json")
	legacyPath := filepath.Join(repository, ".git", "teamup", "project.json")
	canonical := Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x44)}
	legacy := Binding{FormatVersion: 1, ProjectID: deterministicProjectID(t, 0x55)}
	writeBinding(t, canonicalPath, canonical)
	writeBinding(t, legacyPath, legacy)

	selected, err := Init(ctx, repository)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Binding.ProjectID != canonical.ProjectID {
		t.Fatalf("selected ID = %q, want %q", selected.Binding.ProjectID, canonical.ProjectID)
	}
	for path, want := range map[string]Binding{canonicalPath: canonical, legacyPath: legacy} {
		got, readErr := ReadBinding(path)
		if readErr != nil {
			t.Fatalf("ReadBinding(%q): %v", path, readErr)
		}
		if !bindingBytesEqual(got, want) {
			t.Fatalf("binding at %q = %#v, want %#v", path, got, want)
		}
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
	makePrivateDirectory(t, filepath.Dir(path))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// makePrivateDirectory creates path, and any missing parents, so that only
// its owner can use it: mode 0700 on Unix, and on Windows a protected access
// list that does not inherit the trustees of the folder above it, which a
// temporary folder may carry.
func makePrivateDirectory(t *testing.T, path string) {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	if err := ensurePrivateDirectory(path); err != nil {
		t.Fatal(err)
	}
}

// unboundTempDir returns a temporary folder with no Teamup project above it,
// for tests that expect discovery to find nothing. The test's own temporary
// folder is used unless a project binding sits above it, as when the user's
// home folder is itself a project and the temporary folder lies inside it;
// then the folder is made at the top of the same volume.
func unboundTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	var notFound *NotFoundError
	if _, err := Discover(context.Background(), dir); errors.As(err, &notFound) {
		return dir
	}
	top := filepath.VolumeName(dir) + string(filepath.Separator)
	fallback, err := os.MkdirTemp(top, "teamup-project-test-")
	if err != nil {
		t.Fatalf("a project binding lies above %s and %s can't hold a replacement: %v", dir, top, err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fallback) })
	if _, err := Discover(context.Background(), fallback); !errors.As(err, &notFound) {
		t.Fatalf("a project binding lies above %s: %v", fallback, err)
	}
	return fallback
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
