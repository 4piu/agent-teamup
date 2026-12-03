package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

// eventRecord is a Claude session's last turn-level lifecycle observation,
// written by Teamup's command hooks. Command hooks run at launch and while
// no connector is attached, unlike mcp_tool hooks, so a connector that starts
// later recovers the last state from this record. It serves the displayed
// activity only; native routing gates use live hooks received by a running
// connector.
type eventRecord struct {
	Status        string                `json:"status"`
	Reason        *connectorchat.Reason `json:"reason"`
	ObservedAt    time.Time             `json:"observed_at"`
	Event         string                `json:"event"`
	Failure       string                `json:"failure,omitempty"`
	PromptID      string                `json:"prompt_id,omitempty"`
	PersonStarted bool                  `json:"person_started,omitempty"`
}

func (record eventRecord) agentStatus() localroom.AgentStatus {
	observed := record.ObservedAt
	return localroom.AgentStatus{Status: record.Status, Reason: record.Reason, ObservedAt: &observed}
}

// eventRecordDirectory holds one record per Claude session under the
// project's Teamup state; destroy treats it as derived runtime state.
func eventRecordDirectory(projectRoot string) string {
	return filepath.Join(projectRoot, ".teamup", "data", "plugins", "claude")
}

func eventRecordPath(projectRoot, sessionID string) string {
	return filepath.Join(eventRecordDirectory(projectRoot), sessionID+".json")
}

// writeEventRecord replaces the session's record when this observation is
// strictly later than the recorded one. The observation time is taken by the
// caller at hook entry, before waiting for the lock, so a hook delayed by the
// lock cannot appear newer than one that started after it. The lock and the
// atomic rename prevent torn files; they do not order the hooks themselves.
func writeEventRecord(projectRoot, sessionID string, record eventRecord) error {
	directory := eventRecordDirectory(projectRoot)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(directory, sessionID+".lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	// An existing record that cannot be read is kept as it is: replacing it
	// would discard an observation this writer cannot order against.
	current, found, err := readEventRecord(projectRoot, sessionID)
	if err != nil {
		return err
	}
	if found && !record.ObservedAt.After(current.ObservedAt) {
		return nil
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, sessionID+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(encoded); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), eventRecordPath(projectRoot, sessionID))
}

// readEventRecord returns the session's record; found is false when none was
// written. A record that does not parse is an error, never a state.
func readEventRecord(projectRoot, sessionID string) (eventRecord, bool, error) {
	data, err := os.ReadFile(eventRecordPath(projectRoot, sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return eventRecord{}, false, nil
	}
	if err != nil {
		return eventRecord{}, false, err
	}
	var record eventRecord
	if err := json.Unmarshal(data, &record); err != nil || record.ObservedAt.IsZero() {
		return eventRecord{}, false, errors.New("Claude event record is invalid")
	}
	if err := record.agentStatus().Validate(); err != nil {
		return eventRecord{}, false, err
	}
	return record, true, nil
}

// hookEventRecord maps one command-hook input to its record. ok is false for
// hooks that record nothing: subagent events, SessionStart compact (automatic
// compaction runs mid-turn) and events this record does not track.
func hookEventRecord(event, source, failure string, observed time.Time) (eventRecord, bool) {
	var name string
	switch event {
	case "SessionStart":
		// A session that just started, resumed or was cleared waits for input.
		// This is a display-only, best-effort observation.
		if source != "startup" && source != "resume" && source != "clear" {
			return eventRecord{}, false
		}
		return eventRecord{Status: "idle", ObservedAt: observed, Event: "session_start_" + source}, true
	case "UserPromptSubmit":
		name = "user_prompt_submit"
	case "Stop":
		name = "stop"
	case "StopFailure":
		name = "stop_failure"
	case "PermissionRequest":
		name = "permission_request"
	default:
		return eventRecord{}, false
	}
	status, err := claudeEventStatusAt(name, failure, observed)
	if err != nil {
		return eventRecord{}, false
	}
	return eventRecord{Status: status.Status, Reason: status.Reason, ObservedAt: observed, Event: name, Failure: failure}, true
}

// eventRecordPollInterval is how often a connector re-reads its session's
// record; a lifecycle change shows within about this long.
const eventRecordPollInterval = time.Second

// followEventRecord publishes the session's recorded lifecycle observation to
// the bound room for display, until the connector ends. It never sets a
// routing gate: the compatibility idle gate follows live hooks only.
func (connector *Connector) followEventRecord(projectRoot string) {
	if projectRoot == "" {
		return
	}
	connector.mu.Lock()
	if connector.closed || connector.stale || connector.followStop != nil {
		connector.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	connector.followStop = stop
	connector.recordRoot = projectRoot
	connector.watchWG.Add(1)
	connector.mu.Unlock()
	go func() {
		defer connector.watchWG.Done()
		ticker := time.NewTicker(eventRecordPollInterval)
		defer ticker.Stop()
		for {
			connector.publishEventRecord(projectRoot)
			select {
			case <-connector.ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
}

// publishRecordsNow publishes the session's records at once, after a room
// call bound a new room: that call's own result and the room then show the
// last known state instead of an unreported one until the next poll.
func (connector *Connector) publishRecordsNow() {
	connector.mu.Lock()
	root := connector.recordRoot
	connector.mu.Unlock()
	if root != "" {
		connector.publishEventRecord(root)
	}
}

func (connector *Connector) publishEventRecord(projectRoot string) {
	connector.mu.Lock()
	room := connector.room
	unusable := connector.closed || connector.stale
	connector.mu.Unlock()
	if room == nil || unusable {
		return
	}
	record, found, err := readEventRecord(projectRoot, connector.expectedSubject)
	connector.reportRecordError(err)
	if err == nil && found {
		if connector.ownPort != nil {
			connector.ownPort.observeRecord(record)
		}
		connector.observeDeliveryLimit(connector.ctx, room, connector.expectedSubject, record.Event, record.Failure, record.PromptID, record.PersonStarted, record.ObservedAt)
		_ = connector.publishNewerStatus(connector.ctx, room, record.agentStatus())
	}
	connector.publishRuntimeRecord(projectRoot, room)
}

// publishRuntimeRecord publishes the session's recorded runtime items for
// display. localroom keeps only strictly later items and sends nothing when
// none changed, so an unchanged record costs one file read per poll.
func (connector *Connector) publishRuntimeRecord(projectRoot string, room Room) {
	updater, ok := room.(interface {
		UpdateRuntime(context.Context, connectorchat.RuntimePatch) error
	})
	if !ok {
		return
	}
	patch, found, err := readRuntimeRecord(projectRoot, connector.expectedSubject)
	connector.reportRuntimeRecordError(err)
	if err != nil || !found {
		return
	}
	_ = updater.UpdateRuntime(connector.ctx, patch)
}

// reportRuntimeRecordError writes an unusable runtime record's error to
// diagnostics once, until the record is readable again.
func (connector *Connector) reportRuntimeRecordError(err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	connector.statusMu.Lock()
	changed := message != connector.runtimeRecordError
	connector.runtimeRecordError = message
	connector.statusMu.Unlock()
	if changed && message != "" && connector.diagnostics != nil {
		fmt.Fprintf(connector.diagnostics, "teamup: Claude runtime record unusable: %s\n", message)
	}
}

// reportRecordError writes an unusable record's error to diagnostics once,
// until the record is readable again.
func (connector *Connector) reportRecordError(err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	connector.statusMu.Lock()
	changed := message != connector.recordError
	connector.recordError = message
	connector.statusMu.Unlock()
	if changed && message != "" && connector.diagnostics != nil {
		fmt.Fprintf(connector.diagnostics, "teamup: Claude lifecycle record unusable: %s\n", message)
	}
}

// publishNewerStatus publishes a status to the room only when its observation
// is later than the last one this connector published there. Live hooks and
// the record both pass through here, so a reconnect never republishes an
// older recorded observation over a newer live one.
func (connector *Connector) publishNewerStatus(ctx context.Context, room Room, status localroom.AgentStatus) error {
	updater, ok := room.(interface {
		UpdateStatus(context.Context, localroom.AgentStatus) error
	})
	if !ok {
		return errors.New("Claude BYOC room cannot publish native status")
	}
	connector.statusMu.Lock()
	defer connector.statusMu.Unlock()
	if status.ObservedAt == nil {
		return errors.New("Claude status requires an observation time")
	}
	if connector.statusRoom == room && !status.ObservedAt.After(connector.statusAt) {
		return nil
	}
	if err := updater.UpdateStatus(ctx, status); err != nil {
		return err
	}
	connector.statusRoom, connector.statusAt = room, *status.ObservedAt
	return nil
}

// removeRecords removes this session's record files after its member was
// removed from the room (R-10); a failure is reported once.
func (connector *Connector) removeRecords() {
	connector.mu.Lock()
	root := connector.recordRoot
	connector.mu.Unlock()
	if root == "" {
		return
	}
	if err := removeSessionRecords(root, connector.expectedSubject); err != nil && connector.diagnostics != nil {
		fmt.Fprintf(connector.diagnostics, "teamup: Claude session records not removed (tried again at the next start): %v\n", err)
	}
}
