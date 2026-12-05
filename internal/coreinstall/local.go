// Package coreinstall owns project-local core executable activation.
package coreinstall

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// Options is one staged core installation request. CallerDir is explicit for
// development helpers; a manager passing absolute paths may use the project
// root. Neither option installs a project binding.
type Options struct {
	ProjectRoot, BinaryPath, ExpectedSHA256 string
	SourceKind, ArchiveSHA256, SourceRef    string
	CallerDir                               string
	SourceCommit                            string
	SourceDirty                             *bool
	LifecycleLockHeld                       bool
	// Out receives the install's own report; nil means standard output.
	Out              io.Writer
	DeferredDocument *toolchain.Document
	// Activation receives what a deferred install needs for ReportInstalled.
	Activation *Activation
}

// Activation records when a core was activated and whether it replaced one.
type Activation struct {
	At          time.Time
	HadPrevious bool
}

// ReportInstalled does what a prebuilt install does after its commit: it
// refreshes an existing Teamup-owned OpenCode plugin from the new core and
// reports connectors still running an older build (install.md §9 rule 5).
// A deferred install calls it once the new toolchain record is durable.
func ReportInstalled(out io.Writer, projectRoot string, activation Activation) {
	target := filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core")
	refreshOpenCodePlugin(out, projectRoot, target)
	if activation.HadPrevious {
		reportStaleConnectors(out, "/proc", target, activation.At)
	}
}

// Run accepts the source-checkout installer argument shape. The standalone
// manager calls Install directly and does not depend on this parser or helper
// environment variables.
func Run(args []string) error {
	if len(args) == 0 || args[0] != "local" {
		return usage()
	}
	flags := flag.NewFlagSet("local", flag.ContinueOnError)
	projectRoot := flags.String("project", "", "initialized project path (default: caller's current directory)")
	selectedBinary := flags.String("binary", "", "path to a local Teamup executable")
	expectedSHA := flags.String("expected-sha256", "", "expected executable SHA-256")
	if err := flags.Parse(args[1:]); err != nil {
		return usage()
	}
	if flags.NArg() != 0 || *selectedBinary == "" {
		return usage()
	}
	projectProvided := false
	flags.Visit(func(option *flag.Flag) {
		if option.Name == "project" {
			projectProvided = true
		}
	})
	if projectProvided && *projectRoot == "" {
		return usage()
	}
	callerDir, err := installerCallerDirectory()
	if err != nil {
		return err
	}
	return Install(Options{ProjectRoot: *projectRoot, BinaryPath: *selectedBinary, ExpectedSHA256: *expectedSHA,
		SourceKind: "file", CallerDir: callerDir})
}

func supportedPlatform(goos, goarch string) bool {
	return (goos == "linux" && goarch == "amd64") || (goos == "darwin" && goarch == "arm64")
}

// Install validates and activates one exact core artifact in an initialized
// project. It preserves the prior selected pair on pre-activation failure.
func Install(options Options) error {
	if !supportedPlatform(runtime.GOOS, runtime.GOARCH) {
		return errors.New("local project installation currently supports only linux_amd64 and darwin_arm64")
	}
	if options.BinaryPath == "" {
		return errors.New("core binary path is required")
	}
	if options.SourceKind == "" {
		options.SourceKind = "file"
	}
	callerDir := options.CallerDir
	if callerDir == "" {
		var err error
		callerDir, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	projectRoot, selectedBinary := &options.ProjectRoot, &options.BinaryPath
	expectedSHA, sourceKind := &options.ExpectedSHA256, &options.SourceKind
	archiveSHA, sourceRef := &options.ArchiveSHA256, &options.SourceRef
	projectInput := *projectRoot
	if projectInput == "" {
		projectInput = "."
	}
	canonicalProject, err := canonicalProjectPath(callerDir, projectInput)
	if err != nil {
		return err
	}
	*projectRoot = canonicalProject
	*selectedBinary = resolveCallerPath(callerDir, *selectedBinary)
	if (*sourceKind == "file" || *sourceKind == "local") && *sourceRef == "" {
		*sourceRef = *selectedBinary
	}
	info, err := os.Lstat(*selectedBinary)
	if err != nil {
		return err
	}
	if err := ownedExecutable(info); err != nil {
		return fmt.Errorf("source binary: %w", err)
	}
	if _, err := management.Probe(*selectedBinary); err != nil {
		return err
	}
	identity, err := toolchain.ProbeCore(*selectedBinary)
	if err != nil {
		return err
	}
	digest, err := toolchain.SHA256File(*selectedBinary)
	if err != nil {
		return err
	}
	if *expectedSHA != "" && digest != *expectedSHA {
		return errors.New("source executable SHA-256 does not match --expected-sha256")
	}

	binding, err := project.ReadBinding(filepath.Join(*projectRoot, ".teamup", "project.json"))
	if err != nil {
		return fmt.Errorf("project must be initialized: %w", err)
	}
	paths, err := localruntime.ResolvePaths(*projectRoot, binding.ProjectID)
	if err != nil {
		return err
	}
	if !options.LifecycleLockHeld {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
		if err != nil {
			return fmt.Errorf("acquire project lifecycle lock: %w", err)
		}
		defer lock.Release()
	}
	if err := requireQuiescent(paths.DescriptorPath); err != nil {
		return err
	}

	binDir := filepath.Join(*projectRoot, ".teamup", "programs", "core")
	if err := secureBinDir(binDir); err != nil {
		return err
	}
	target := filepath.Join(binDir, "teamup-core")
	if err := recoverPending(*projectRoot, target); err != nil {
		return fmt.Errorf("recover interrupted installation: %w", err)
	}
	oldInfo, oldErr := os.Lstat(target)
	oldExists := oldErr == nil
	if oldErr != nil && !errors.Is(oldErr, os.ErrNotExist) {
		return oldErr
	}
	if oldExists {
		if err := ownedExecutable(oldInfo); err != nil {
			return fmt.Errorf("existing project executable: %w", err)
		}
		if err := toolchain.VerifyCore(*projectRoot, target); err != nil {
			return fmt.Errorf("existing installation requires repair: %w", err)
		}
	} else if _, err := toolchain.Read(*projectRoot); err == nil {
		return errors.New("toolchain exists but project executable is missing; repair required")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("existing toolchain: %w", err)
	}

	stage, err := os.CreateTemp(binDir, ".teamup-stage-")
	if err != nil {
		return err
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath)
	if err := copyBinary(stage, *selectedBinary); err != nil {
		stage.Close()
		return err
	}
	if err := stage.Close(); err != nil {
		return err
	}
	stagedSHA, err := toolchain.SHA256File(stagePath)
	if err != nil {
		return err
	}
	if stagedSHA != digest {
		return errors.New("source executable changed during staging")
	}
	stagedIdentity, err := toolchain.ProbeCore(stagePath)
	if err != nil {
		return err
	}
	if _, err := management.Probe(stagePath); err != nil {
		return err
	}
	if stagedIdentity != identity {
		return errors.New("source executable build identity changed during staging")
	}

	origin := toolchain.Origin{Kind: *sourceKind, Path: *sourceRef}
	if *sourceKind == "dir" {
		origin.Commit, origin.Dirty = &options.SourceCommit, options.SourceDirty
	}
	core := toolchain.Core{Source: *sourceKind, SourceRef: *sourceRef, Origin: origin, Version: identity.Version, Commit: identity.Commit,
		BuildTime: identity.BuildTime, ArchiveSHA256: *archiveSHA, ExecutableSHA256: digest}
	if err := (toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: core}).Validate(); err != nil {
		return fmt.Errorf("invalid core artifact source: %w", err)
	}
	backup := ""
	oldDigest := ""
	if oldExists {
		oldDigest, err = toolchain.SHA256File(target)
		if err != nil {
			return err
		}
		backupFile, err := os.CreateTemp(binDir, ".teamup-backup-")
		if err != nil {
			return err
		}
		backup = backupFile.Name()
		if err := backupFile.Close(); err != nil {
			return err
		}
		if err := os.Remove(backup); err != nil {
			return err
		}
		if err := os.Link(target, backup); err != nil {
			return err
		}
		if err := syncDir(binDir); err != nil {
			os.Remove(backup)
			return err
		}
	}
	record := installRecovery{FormatVersion: 1, OldSHA256: oldDigest, NewSHA256: digest, Backup: filepath.Base(backup)}
	if !oldExists {
		record.Backup = ""
	}
	if err := publishRecovery(*projectRoot, record); err != nil {
		if backup != "" {
			_ = os.Remove(backup)
		}
		return err
	}
	activated := time.Now()
	if err := os.Rename(stagePath, target); err != nil {
		_ = recoverPending(*projectRoot, target)
		return err
	}
	if err := syncDir(binDir); err != nil {
		_ = recoverPending(*projectRoot, target)
		return err
	}
	if options.DeferredDocument != nil {
		options.DeferredDocument.Core = core
		if options.Activation != nil {
			*options.Activation = Activation{At: activated, HadPrevious: oldExists}
		}
		err = nil
	} else if oldExists {
		err = toolchain.Update(*projectRoot, func(doc *toolchain.Document) error { doc.Core = core; return nil })
	} else {
		err = toolchain.Create(*projectRoot, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: core, Plugins: map[string]toolchain.Plugin{}})
	}
	if err != nil {
		_ = recoverPending(*projectRoot, target)
		return fmt.Errorf("publish toolchain: %w", err)
	}
	if options.DeferredDocument != nil {
		return nil
	}
	if err := toolchain.VerifyCore(*projectRoot, target); err != nil {
		return fmt.Errorf("installed pair requires repair: %w", err)
	}
	if err := recoverPending(*projectRoot, target); err != nil {
		return fmt.Errorf("finalize installation: %w", err)
	}
	plugininstall.MaintainLocked(context.Background(), *projectRoot, os.Stderr)
	out := options.Out
	if out == nil {
		out = os.Stdout
	}
	fmt.Fprintf(out, "installed teamup-core %s (%s) at %s\n", identity.Version, digest, target)
	refreshOpenCodePlugin(out, *projectRoot, target)
	if oldExists {
		reportStaleConnectors(out, "/proc", target, activated)
	}
	return nil
}

// FinishTransaction finalizes a deferred activation after the new toolchain
// document is durable. RollbackTransaction restores the old executable while
// the old document is still durable.
func FinishTransaction(projectRoot string) error {
	return recoverPending(projectRoot, filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core"))
}
func RollbackTransaction(projectRoot string) error {
	return recoverPending(projectRoot, filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core"))
}

func usage() error {
	return errors.New("usage: scripts/install.sh local [--project PATH] --binary PATH [--expected-sha256 64-hex-digest]")
}

func installerCallerDirectory() (string, error) {
	directory := os.Getenv("TEAMUP_INSTALL_CALLER_DIR")
	if directory == "" {
		var err error
		directory, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve caller directory: %w", err)
		}
	}
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
		return "", errors.New("caller directory is not a clean absolute path")
	}
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil || canonical != directory {
		return "", errors.New("caller directory is not canonical")
	}
	return directory, nil
}

func resolveCallerPath(callerDir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(callerDir, path)
}

func canonicalProjectPath(callerDir, path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(resolveCallerPath(callerDir, path))
	if err != nil {
		return "", fmt.Errorf("resolve --project: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("--project must resolve to a real directory")
	}
	return filepath.Clean(resolved), nil
}

func ownedExecutable(info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("must be a regular file, not a symlink")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("must be owned by current user")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("must not be writable by group or others")
	}
	if info.Mode().Perm()&0o111 == 0 {
		return errors.New("must be executable")
	}
	return nil
}

func secureBinDir(path string) error {
	parent := filepath.Dir(path)
	if err := os.Mkdir(parent, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if info, err := os.Lstat(parent); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("unsafe .teamup/programs directory")
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("unsafe .teamup/programs/core directory")
	}
	return nil
}

func requireQuiescent(path string) error {
	descriptor, err := localruntime.ReadDescriptor(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot establish project quiescence: %w", err)
	}
	processState, _ := localruntime.InspectLiveProcess(descriptor)
	if processState != localruntime.LiveProcessAbsent {
		root := filepath.Dir(filepath.Dir(filepath.Dir(path)))
		if err := localruntime.CheckProjectRoot(root, descriptor.ProjectRoot, descriptor.ProjectRootDevice, descriptor.ProjectRootInode, false); err != nil {
			return err
		}
	}
	if processState == localruntime.LiveProcessSame {
		return errors.New("project server is active; stop it before installing")
	}
	return nil
}

func copyBinary(dst *os.File, source string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if _, err := io.Copy(dst, in); err != nil {
		return err
	}
	if err := dst.Chmod(0o700); err != nil {
		return err
	}
	return dst.Sync()
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// The record is durable before the executable rename. A launch during an
// interruption fails its exact pin check; a later installer run resolves the
// record under the lifecycle lock before proceeding.
type installRecovery struct {
	FormatVersion int    `json:"format_version"`
	OldSHA256     string `json:"old_sha256,omitempty"`
	NewSHA256     string `json:"new_sha256"`
	Backup        string `json:"backup,omitempty"`
}

func recoveryPath(root string) string { return filepath.Join(root, ".teamup", "core-install.json") }

func publishRecovery(root string, record installRecovery) error {
	if err := validateRecovery(record); err != nil {
		return err
	}
	path := recoveryPath(root)
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".core-install-stage-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(append(data, '\n')); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		return fmt.Errorf("publish recovery record: %w", err)
	}
	return syncDir(filepath.Dir(path))
}

func recoverPending(root, target string) error {
	path := recoveryPath(root)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 4096 {
		return errors.New("unsafe core install recovery record")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("core install recovery record has wrong owner")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var record installRecovery
	if err := decoder.Decode(&record); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("invalid trailing recovery record data")
	}
	if err := validateRecovery(record); err != nil {
		return err
	}
	backup := ""
	if record.Backup != "" {
		backup = filepath.Join(filepath.Dir(target), record.Backup)
	}
	doc, pinErr := toolchain.Read(root)
	if pinErr != nil && !errors.Is(pinErr, os.ErrNotExist) {
		return pinErr
	}
	pinSHA := ""
	if pinErr == nil {
		pinSHA = doc.Core.ExecutableSHA256
	}
	if pinSHA != record.OldSHA256 && pinSHA != record.NewSHA256 {
		return errors.New("toolchain pin changed outside pending install")
	}
	targetSHA, err := checkedDigest(target)
	if err != nil {
		return err
	}
	if pinSHA == record.NewSHA256 {
		if targetSHA != record.NewSHA256 {
			return errors.New("new toolchain pin has mismatched executable")
		}
	} else if record.OldSHA256 == "" {
		if targetSHA != "" && targetSHA != record.NewSHA256 {
			return errors.New("unrecognized executable during initial install recovery")
		}
		if targetSHA != "" {
			if err := os.Remove(target); err != nil {
				return err
			}
			if err := syncDir(filepath.Dir(target)); err != nil {
				return err
			}
		}
	} else if targetSHA != record.OldSHA256 {
		if targetSHA != "" && targetSHA != record.NewSHA256 {
			return errors.New("unrecognized executable during install recovery")
		}
		backupSHA, err := checkedDigest(backup)
		if err != nil {
			return err
		}
		if backupSHA != record.OldSHA256 {
			return errors.New("old executable backup is missing or mismatched")
		}
		if err := os.Rename(backup, target); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(target)); err != nil {
			return err
		}
	}
	if backup != "" {
		backupSHA, err := checkedDigest(backup)
		if err != nil {
			return err
		}
		if backupSHA != "" && backupSHA != record.OldSHA256 {
			return errors.New("old executable backup has mismatched digest")
		}
		if backupSHA != "" {
			if err := os.Remove(backup); err != nil {
				return err
			}
		}
		if err := syncDir(filepath.Dir(target)); err != nil {
			return err
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func checkedDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := ownedExecutable(info); err != nil {
		return "", err
	}
	return toolchain.SHA256File(path)
}

func validateRecovery(record installRecovery) error {
	if record.FormatVersion != 1 || len(record.NewSHA256) != 64 || !hexDigest(record.NewSHA256) {
		return errors.New("invalid core install recovery record")
	}
	if record.OldSHA256 == "" {
		if record.Backup != "" {
			return errors.New("initial install has unexpected backup")
		}
		return nil
	}
	if !hexDigest(record.OldSHA256) || !strings.HasPrefix(record.Backup, ".teamup-backup-") || filepath.Base(record.Backup) != record.Backup {
		return errors.New("invalid core install backup identity")
	}
	return nil
}

func hexDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// refreshOpenCodePlugin asks the freshly installed core to re-render an existing Teamup-owned OpenCode plugin from its own
// bundle, so an upgrade leaves no stale plugin behind. A project without one is never written. A failure is reported, not
// fatal: the upgrade has happened, and "teamup connector opencode install" does the same by hand.
func refreshOpenCodePlugin(out io.Writer, projectRoot, core string) {
	command := exec.Command(core, "connector", "opencode", "refresh")
	command.Dir = projectRoot
	output, err := command.CombinedOutput()
	if text := strings.TrimSpace(string(output)); text != "" {
		fmt.Fprintln(out, text)
	}
	if err != nil {
		fmt.Fprintf(out, "could not refresh the OpenCode plugin (run 'teamup connector opencode install' in the project): %v\n", err)
	}
}
