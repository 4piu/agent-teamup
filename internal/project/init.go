package project

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/identity"
)

// Init creates or reuses the binding for selectedRoot. Publication is atomic
// and never replaces an existing file.
func Init(ctx context.Context, selectedRoot string) (Project, error) {
	root, err := canonicalExistingDirectory(selectedRoot)
	if err != nil {
		return Project{}, &InvalidError{Path: selectedRoot, Err: err}
	}
	git, err := inspectGit(ctx, root)
	if err != nil {
		return Project{}, &InvalidError{Path: root, Err: err}
	}

	kind := KindFilesystem
	target := filepath.Join(root, ".teamup", "project.json")
	var equalScopePeer string
	if git != nil {
		root = git.worktreeTop
		kind = KindGit
		target = gitBindingPath(git)
		equalScopePeer = filepath.Join(root, ".teamup", "project.json")
	}

	binding, exists, err := readBindingIfExists(target)
	if err != nil {
		return Project{}, err
	}
	if !exists {
		if equalScopePeer != "" {
			peer, peerExists, peerErr := readBindingIfExists(equalScopePeer)
			if peerErr != nil {
				return Project{}, peerErr
			}
			if peerExists {
				binding = peer
				exists = true
			}
		}
		if !exists {
			projectID, generateErr := identity.Generate("prj")
			if generateErr != nil {
				return Project{}, fmt.Errorf("project: generate ID: %w", generateErr)
			}
			binding = Binding{FormatVersion: bindingFormatVersion, ProjectID: projectID}
		}
	}

	winner, err := publishBinding(target, binding)
	if err != nil {
		return Project{}, err
	}
	result := Project{Root: root, BindingPath: target, Binding: winner, Kind: kind}

	if equalScopePeer != "" {
		peer, peerExists, peerErr := readBindingIfExists(equalScopePeer)
		if peerErr != nil {
			return Project{}, peerErr
		}
		if peerExists && !bindingBytesEqual(winner, peer) {
			return Project{}, &ConflictError{
				Root:       root,
				FirstPath:  target,
				FirstID:    winner.ProjectID,
				SecondPath: equalScopePeer,
				SecondID:   peer.ProjectID,
			}
		}
	}
	return result, nil
}

func publishBinding(path string, proposed Binding) (Binding, error) {
	encoded, err := encodeBinding(proposed)
	if err != nil {
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	parent := filepath.Dir(path)
	if err := ensurePrivateDirectory(parent); err != nil {
		return Binding{}, &InvalidError{Path: parent, Err: err}
	}

	temporary, err := os.CreateTemp(parent, ".project.json.tmp-")
	if err != nil {
		return Binding{}, &InvalidError{Path: parent, Err: err}
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	closed := false
	closeTemporary := func() error {
		if closed {
			return nil
		}
		closed = true
		return temporary.Close()
	}
	defer closeTemporary()

	if err := temporary.Chmod(0o600); err != nil {
		return Binding{}, &InvalidError{Path: temporaryPath, Err: err}
	}
	if _, err := temporary.Write(encoded); err != nil {
		return Binding{}, &InvalidError{Path: temporaryPath, Err: err}
	}
	if err := temporary.Sync(); err != nil {
		return Binding{}, &InvalidError{Path: temporaryPath, Err: err}
	}
	if err := closeTemporary(); err != nil {
		return Binding{}, &InvalidError{Path: temporaryPath, Err: err}
	}

	if err := os.Link(temporaryPath, path); err != nil {
		if errors.Is(err, fs.ErrExist) {
			winner, readErr := ReadBinding(path)
			if readErr != nil {
				return Binding{}, readErr
			}
			return winner, nil
		}
		return Binding{}, &InvalidError{Path: path, Err: err}
	}
	if err := syncDirectory(parent); err != nil {
		return Binding{}, &InvalidError{Path: parent, Err: err}
	}
	return proposed, nil
}

func ensurePrivateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("private binding path is not a real directory")
	}
	return os.Chmod(path, 0o700)
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
