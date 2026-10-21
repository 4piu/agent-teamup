package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/processfacts"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

var ErrProcessSnapshotUnavailable = errors.New("process snapshot unavailable")

// ProcessService owns the latest process snapshot for each retained binding.
type ProcessService struct {
	store             *store.Store
	scanner           processfacts.Scanner
	cache             *processfacts.Cache
	workspace         string
	staleAfterSeconds int64
}

func NewProcessService(state *store.Store, workspace string, baselines processfacts.Baselines, interval time.Duration, argv, cwd int) *ProcessService {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return &ProcessService{store: state, workspace: workspace, staleAfterSeconds: int64(2 * interval / time.Second), cache: processfacts.NewCache(), scanner: processfacts.Scanner{Reader: processfacts.LinuxReader{}, Baselines: baselines, ArgvBytes: argv, CWDBytes: cwd}}
}

// SetHelperExecutables names the canonical executables whose processes are Teamup helpers.
func (s *ProcessService) SetHelperExecutables(paths []string) { s.scanner.HelperExecutables = paths }

// HelperExecutables returns the canonical paths of the manager's own executable (which serves both proxy modes) and
// of the project core each profile launches. Paths that cannot be resolved are left out.
func HelperExecutables(document config.Document) []string {
	var paths []string
	add := func(path string, err error) {
		if err != nil || path == "" {
			return
		}
		canonical, err := processfacts.CanonicalExecutable(path)
		if err != nil {
			return
		}
		for _, existing := range paths {
			if existing == canonical {
				return
			}
		}
		paths = append(paths, canonical)
	}
	add(os.Executable())
	add(resolveTeamupExecutable("", document.Workspace))
	for _, profile := range document.Profiles {
		add(resolveTeamupExecutable(profile.TeamupBinary, document.Workspace))
	}
	return paths
}

func (s *ProcessService) Processes(ctx context.Context, bindingID string, fresh bool, limit int, cursor string) (processfacts.Page, error) {
	if runtime.GOOS != "linux" {
		return processfacts.Page{}, errors.New("os_unsupported")
	}
	binding, err := s.store.Get(ctx, bindingID)
	if err != nil {
		return processfacts.Page{}, err
	}
	if !s.cachedEligible(binding) {
		return processfacts.Page{}, ErrProcessSnapshotUnavailable
	}
	if fresh && s.cache.FreshAllowed(bindingID) {
		if err := s.Scan(ctx); err != nil {
			return processfacts.Page{}, err
		}
	}
	snap, ok := s.cache.Get(bindingID)
	if !ok {
		if err := s.Scan(ctx); err != nil {
			return processfacts.Page{}, err
		}
		snap, ok = s.cache.Get(bindingID)
	}
	if !ok {
		return processfacts.Page{}, ErrProcessSnapshotUnavailable
	}
	return processfacts.Paginate(snap, limit, cursor)
}

// Scan performs one /proc read for every eligible binding.
func (s *ProcessService) Scan(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	var after string
	targets := []processfacts.Target{}
	for {
		bindings, next, err := s.store.List(ctx, after, 100)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			if !processScanEligible(b) {
				continue
			}
			record, found, err := s.store.NativeProcess(ctx, b.ID)
			if err != nil {
				return err
			}
			target := processTarget(b, s.workspace)
			if found && !record.Exited {
				target.Root = record.Identity
			}
			targets = append(targets, target)
		}
		if next == "" {
			break
		}
		after = next
	}
	all, err := s.scanner.Scan(targets)
	if err != nil {
		return err
	}
	s.cache.Replace(all)
	return nil
}

func processScanEligible(binding store.Binding) bool {
	if binding.BindingState != "managed" || binding.TurnState != "idle" {
		return false
	}
	return binding.ControllerState == "ready" || binding.ControllerState == "none"
}
func (s *ProcessService) cachedEligible(binding store.Binding) bool {
	if processScanEligible(binding) {
		return true
	}
	s.cache.Delete(binding.ID)
	return false
}
func (s *ProcessService) Summary(binding store.Binding) (processfacts.Summary, bool) {
	if !s.cachedEligible(binding) {
		return processfacts.Summary{}, false
	}
	summary, ok := s.cache.Summary(binding.ID)
	if ok {
		summary.StaleAfterSeconds = s.staleAfterSeconds
	}
	return summary, ok
}
func (s *ProcessService) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	_ = s.Scan(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.Scan(ctx)
		}
	}
}

func processTarget(binding store.Binding, defaultWorkspace string) processfacts.Target {
	version := ""
	workspace := defaultWorkspace
	var snapshot profileSnapshot
	if json.Unmarshal(binding.ProfileSnapshot, &snapshot) == nil {
		version = snapshot.Profile.SupportedVersion
		if snapshot.Profile.Workspace != "" {
			workspace = snapshot.Profile.Workspace
		}
	}
	return processfacts.Target{BindingID: binding.ID, Workspace: workspace, Adapter: binding.AdapterID, Version: version}
}

type contextProfilePreparer interface {
	PrepareContext(context.Context, config.Profile) (config.Profile, error)
}
type profilePreparer interface {
	Prepare(config.Profile) (config.Profile, error)
}

func prepareRuntime(ctx context.Context, runtime profilePreparer, profile config.Profile) (config.Profile, error) {
	if contextual, ok := runtime.(contextProfilePreparer); ok {
		return contextual.PrepareContext(ctx, profile)
	}
	return runtime.Prepare(profile)
}
