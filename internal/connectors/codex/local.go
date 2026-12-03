package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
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
	subject     string
	codexBinary string
	pushMu      sync.Mutex
	pushStarted bool

	// The own-session observer exclusively owns native activity observation.
	nativeActivity nativeActivity
	nativeIdle     atomic.Bool
	rollout        *rolloutObserver
	runtimeWarned  bool
	wake           chan struct{} // a hook changed the display; publish it now
}

var errLocalRoomClosed = errors.New("Codex room is closed")

func codexBYOCProfile() connectorchat.Profile {
	return connectorchat.Profile{AdapterID: AdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: ""}
}

func newLocalRoom(parent context.Context, subject, codexBinary, expectedRoomID string) (Room, error) {
	room, err := newCodexRoom(parent, parent, codexBinary, localroom.Options{Profile: codexBYOCProfile(), Subject: subject, ExpectedRoomID: expectedRoomID}, false)
	if err != nil {
		return nil, err
	}
	return room, nil
}

// Setup is request-bounded; the resulting room belongs to the router lifetime,
// not the request that prepared it. No native input can run before startPush.
func newPreparedRoom(setup, lifetime context.Context, subject, codexBinary, expectedRoomID string) (pushRoom, error) {
	room, err := newCodexRoom(lifetime, setup, codexBinary, localroom.Options{
		Profile: codexBYOCProfile(), Subject: subject, ExpectedRoomID: expectedRoomID,
	}, true)
	if err != nil {
		return nil, err
	}
	return room, nil
}

// NewManagedLocalRoom joins the host's exact worker without native queue or
// activity observation. The worker actor owns native state and turn creation.
func NewManagedLocalRoom(parent context.Context, subject, member string, link *managedlink.Link, projectRoot string) (*localRoom, error) {
	options := localroom.Options{ProjectRoot: projectRoot, Profile: managedBootstrapProfile(), Subject: subject, ManagedMemberID: member,
		NativeSupport: connectorchat.NativeSupport{Queue: true}}
	if link != nil {
		options.OnAttached = func(ctx context.Context) { _ = link.Joined(ctx) }
		options.OnConnection = func(ctx context.Context, connected bool) {
			send, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			state := "lost"
			if connected {
				state = "connected"
			}
			_ = link.Status(send, state)
		}
	}
	shared, err := localroom.New(connectorchat.Passive(parent), options)
	if err != nil {
		return nil, err
	}
	room := &localRoom{Room: shared, subject: subject}
	if link != nil {
		if err := shared.StartDelivery(link.Port(room, ManagedAdapterID, "Codex")); err != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
			defer cancel()
			return nil, errors.Join(err, shared.Close(closeCtx))
		}
	}
	return room, nil
}

func newCodexRoom(lifetime, setup context.Context, codexBinary string, options localroom.Options, deferPush bool) (*localRoom, error) {
	resolved, err := exec.LookPath(codexBinary)
	if err != nil {
		return nil, fmt.Errorf("locate Codex queue executable: %w", err)
	}
	options.RequestTimeout = localRequestTimeout
	options.NativeSupport = connectorchat.NativeSupport{Queue: true}
	shared, err := localroom.NewWithSetup(lifetime, setup, options)
	if err != nil {
		return nil, err
	}
	room := &localRoom{Room: shared, subject: options.Subject, codexBinary: resolved,
		rollout: newRolloutObserver(options.Subject), wake: make(chan struct{}, 1)}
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
	if err := room.Room.StartDelivery(ownQueuePort{room: room}); err != nil {
		return err
	}
	if err := room.Room.StartWorker(room.observeOwnSession); err != nil {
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
