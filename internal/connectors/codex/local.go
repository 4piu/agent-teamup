package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/project"
)

const (
	localRequestTimeout        = 10 * time.Second
	nativeActivityPollInterval = 250 * time.Millisecond
)

// localRoom adds only Codex-native work to the shared session engine. Lease,
// pin, epoch, generation, instructions, reconnect and cleanup have one owner:
// Room. In particular, no native input can run before startPush is admitted.
type localRoom struct {
	*localroom.Room
	subject       string
	codexBinary   string
	managedDriver ManagedDriver
	pushMu        sync.Mutex
	pushStarted   bool

	// The admitted wake worker exclusively owns native activity observation.
	lastStatusRefresh time.Time
	nativeActivity    nativeActivity
	rollout           *rolloutObserver
	runtimeWarned     bool

	// The failed-turn episode (see failure_episode.go) belongs to the wake loop, which is its only user.
	episode         failureEpisode
	lastObservation nativeObservation
	fenceActive     bool // the last fence read showed the delivery fence active
	fenceFresh      bool // a reset wake just read the fence released, so the due start needs no second read
	projectRoot     string
	clock           func() time.Time
	retryBounds     func() (time.Duration, time.Duration, error)
}

var errLocalRoomClosed = errors.New("Codex room is closed")

func codexBYOCProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Codex BYOC conversation"}
}

func newLocalRoom(parent context.Context, subject, codexBinary, expectedRoomID string) (Room, error) {
	return newLocalRoomWithManagedDriverAndProfileAndRoom(parent, subject, codexBinary, nil, codexBYOCProfile(), expectedRoomID)
}

// Setup is request-bounded; the resulting room belongs to the router lifetime,
// not the request that prepared it. No native input can run before startPush.
func newPreparedRoom(setup, lifetime context.Context, subject, codexBinary, expectedRoomID string) (pushRoom, error) {
	room, err := newCodexRoom(lifetime, setup, codexBinary, nil, localroom.Options{
		Profile: codexBYOCProfile(), Subject: subject, ExpectedRoomID: expectedRoomID,
	}, true)
	if err != nil {
		return nil, err
	}
	return room, nil
}

func newLocalRoomWithManagedDriverAndProfile(parent context.Context, subject, codexBinary string, driver ManagedDriver, profile connectorchat.Profile) (Room, error) {
	return newLocalRoomWithManagedDriverAndProfileAndRoom(parent, subject, codexBinary, driver, profile, "")
}

func newLocalRoomWithManagedDriverAndProfileAndRoom(parent context.Context, subject, codexBinary string, driver ManagedDriver, profile connectorchat.Profile, expectedRoomID string) (Room, error) {
	room, err := newCodexRoom(parent, parent, codexBinary, driver, localroom.Options{
		Profile: profile, Subject: subject, ExpectedRoomID: expectedRoomID,
	}, false)
	if err != nil {
		return nil, err
	}
	return room, nil
}

func newCodexRoom(lifetime, setup context.Context, codexBinary string, driver ManagedDriver, options localroom.Options, deferPush bool) (*localRoom, error) {
	resolved, err := exec.LookPath(codexBinary)
	if err != nil {
		return nil, fmt.Errorf("locate Codex queue executable: %w", err)
	}
	options.RequestTimeout = localRequestTimeout
	options.NativeSupport = connectorchat.NativeSupport{Queue: driver == nil, Start: driver != nil, Steer: driver != nil}
	if driver != nil {
		contextDriver, ok := driver.(interface {
			ManagedBootstrapContext(context.Context) (connectorchat.ManagedContext, error)
		})
		if !ok {
			return nil, errors.New("managed Codex bootstrap authority is unavailable")
		}
		value, err := contextDriver.ManagedBootstrapContext(setup)
		if err != nil {
			return nil, err
		}
		options.ManagedContext = &value
		setup = connectorchat.Passive(setup)
	}
	shared, err := localroom.NewWithSetup(lifetime, setup, options)
	if err != nil {
		return nil, err
	}
	room := &localRoom{Room: shared, subject: options.Subject, codexBinary: resolved, managedDriver: driver, projectRoot: options.ProjectRoot}
	if !deferPush {
		if err := room.startPush(); err != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
			defer cancel()
			return nil, errors.Join(err, shared.Close(closeCtx))
		}
	}
	return room, nil
}

// Native-pump idempotency is adapter-owned; admission and draining belong to
// the shared room. A late promotion cannot add a worker after its fence.
func (room *localRoom) startPush() error {
	room.pushMu.Lock()
	defer room.pushMu.Unlock()
	select {
	case <-room.Fenced():
		return errors.Join(errLocalRoomClosed, room.TerminalCause())
	default:
	}
	if room.pushStarted {
		return nil
	}
	if room.managedDriver == nil {
		if err := room.Room.StartDelivery(ownQueuePort{room: room}); err != nil {
			return err
		}
		if err := room.Room.StartWorker(room.observeOwnSession); err != nil {
			return err
		}
	} else if err := room.Room.StartWorker(room.wakes); err != nil {
		return err
	}
	room.pushStarted = true
	return nil
}

func (room *localRoom) ensureConnected(ctx context.Context) error {
	return room.Room.EnsureConnected(ctx)
}
func (room *localRoom) isConnected() bool { return room.Room.Connected() }

func verifyCodexRoomIntent(ctx context.Context, expectedRoomID string) error {
	if expectedRoomID == "" {
		return nil // Manager-owned connectors are bound by their manager.
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	selected, err := project.Discover(ctx, cwd)
	if err != nil {
		return err
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("Codex connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}
