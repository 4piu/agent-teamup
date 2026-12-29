// Package hostservice owns the host's service loop. It never reads a manager
// database or dispatches the predecessor service-operation catalog.
package hostservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/antigravityadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/managedlink"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencodeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/worker"
)

type Client interface {
	worker.HostConnection
	ServiceContext(context.Context) (teamup.ServiceContext, error)
	Publish(context.Context, bool, []teamup.PublishedOperation) error
	WatchEvents(context.Context, int64, func(teamup.Event), func(int64)) (int64, error)
}
type Factory func() adapter.Adapter

func newClaudeFactory(current *atomic.Pointer[config.Document]) Factory {
	cache := &claudeadapter.CandidateCache{}
	return func() adapter.Adapter {
		d := current.Load()
		binary := d.ClaudeBinary
		if binary == "" {
			binary = "claude"
		}
		return &claudeadapter.Adapter{Executable: binary, ConfigDir: claudeConfigDir(), Project: d.Workspace, CandidateCache: cache, MaxCandidates: maxCandidates(d)}
	}
}

// clock is the time the refresh intervals count against; tests replace it.
var clock = time.Now

func Run(ctx context.Context, b teamup.Bootstrap, room Client) error { return run(ctx, b, room, nil) }

func run(ctx context.Context, b teamup.Bootstrap, room Client, factory Factory) (runErr error) {
	conversationRoom, _ := room.(conversationClient)
	reporter := &candidateReportClient{Client: room}
	room = reporter
	base, err := config.Base(b.DataPath)
	if err != nil {
		return err
	}
	var current atomic.Pointer[config.Document]
	type limitPolicy struct {
		Mode            string `json:"limit_resume"`
		RetryIntervalMS int64  `json:"limit_retry_interval_ms"`
	}
	var currentLimitPolicy atomic.Pointer[limitPolicy]
	var appliedSections map[string]json.RawMessage
	apply := func(c *teamup.PluginConfig) error {
		var sections map[string]json.RawMessage
		policy := limitPolicy{Mode: settings.LimitResumeAlways, RetryIntervalMS: settings.DefaultLimitRetryIntervalMS}
		if c != nil {
			sections = c.Sections
			if raw := sections["limit_resume"]; raw != nil {
				if err := json.Unmarshal(raw, &policy); err != nil {
					return err
				}
				resolved := settings.Defaults()
				resolved.LimitResume, resolved.LimitRetryIntervalMS = policy.Mode, policy.RetryIntervalMS
				if err := resolved.Validate(); err != nil {
					return err
				}
			}
		}
		d, e := base.WithSections(sections["templates"], sections["plugin"])
		if e != nil {
			return e
		}
		current.Store(&d)
		currentLimitPolicy.Store(&policy)
		appliedSections = sections
		return nil
	}
	service, err := room.ServiceContext(ctx)
	if err != nil {
		return err
	}
	if err = apply(service.Config); err != nil {
		return err
	}
	factories := map[string]Factory{}
	if factory != nil {
		factories[factory().ID()] = factory
	} else {
		factories[config.ClaudeAdapterID] = newClaudeFactory(&current)
		historyPaths := &conversation.PathCache{}
		factories[config.CodexAdapterID] = func() adapter.Adapter {
			d := current.Load()
			binary := d.CodexBinary
			if binary == "" {
				binary = "codex"
			}
			return &codexadapter.Adapter{Executable: binary, Project: d.Workspace, MaxCandidates: maxCandidates(d), HistoryPaths: historyPaths}
		}
		factories[config.CopilotAdapterID] = func() adapter.Adapter {
			d := current.Load()
			return &copilotadapter.Adapter{Executable: d.CopilotBinary, Project: d.Workspace, MaxCandidates: maxCandidates(d)}
		}
		factories[config.AntigravityAdapterID] = func() adapter.Adapter {
			d := current.Load()
			return &antigravityadapter.Adapter{Executable: d.AntigravityBinary, Project: d.Workspace, MaxCandidates: maxCandidates(d)}
		}
		factories[config.OpenCodeAdapterID] = func() adapter.Adapter {
			d := current.Load()
			return &opencodeadapter.Adapter{Executable: d.OpenCodeBinary, Project: d.Workspace, MaxCandidates: maxCandidates(d)}
		}
	}
	s, err := worker.OpenHostStore(ctx, filepath.Join(base.Workspace, ".teamup", "data", "host", b.ServiceID+".sqlite3"), b.ProjectID, b.ServiceID)
	if err != nil {
		return err
	}
	defer s.Close()
	trace := newDeliveryTrace(base.Workspace)
	defer trace.close()
	socket, err := managedlink.SocketPath(base.Workspace, b.SocketPath)
	if err != nil {
		return err
	}
	var linkServer atomic.Pointer[managedlink.Server]
	makeLoadedOrReserved := func(ctx context.Context, w worker.WorkerRecord) (*worker.Actor, error) {
		factory, ok := factories[w.Adapter]
		if !ok {
			return nil, fmt.Errorf("Unknown app: %s.", w.Adapter)
		}
		app := factory()
		trace.apps.Store(w.MemberID, appName(w.Adapter))
		if app.ID() != w.Adapter {
			return nil, fmt.Errorf("Unknown app: %s.", w.Adapter)
		}
		opts := worker.ActorOptions{AppName: appName(w.Adapter), Log: func(s string) { log.Print(s) }, JoinTimeout: func() time.Duration { v, _ := current.Load().WorkerStartTimeout(); return v }, LimitRetryInterval: func() time.Duration {
			return time.Duration(currentLimitPolicy.Load().RetryIntervalMS) * time.Millisecond
		}, LimitResumePolicy: func() string { return currentLimitPolicy.Load().Mode }, RecoveryWarning: func() time.Duration { v, _ := current.Load().RecoveryWarning(); return v }, Environment: func(member, nonce string) []string {
			if a, ok := app.(*claudeadapter.Adapter); ok {
				a.Executable = current.Load().ClaudeBinary
				if a.Executable == "" {
					a.Executable = "claude"
				}
			}
			if a, ok := app.(*codexadapter.Adapter); ok {
				a.Executable = current.Load().CodexBinary
				if a.Executable == "" {
					a.Executable = "codex"
				}
			}
			if a, ok := app.(*copilotadapter.Adapter); ok {
				a.Executable = current.Load().CopilotBinary
			}
			if a, ok := app.(*opencodeadapter.Adapter); ok {
				a.Executable = current.Load().OpenCodeBinary
			}
			if a, ok := app.(*antigravityadapter.Adapter); ok {
				a.Executable = current.Load().AntigravityBinary
			}
			return append(os.Environ(), "TEAMUP_MANAGED_LINK="+socket, "TEAMUP_MANAGED_MEMBER="+member, "TEAMUP_MANAGED_NONCE="+nonce)
		}}
		opts.UsageFailure = func(err error) { trace.usageFailure(w.MemberID, opts.AppName, err) }
		opts.TraceNote = func(requestID, note string) { trace.turnNote(w.MemberID, requestID, note) }
		if a, ok := app.(*antigravityadapter.Adapter); ok {
			a.TraceNote = opts.TraceNote
		}
		opts.TurnEnded = func(requestID, outcome string) { trace.turnEnded(w.MemberID, requestID, outcome) }
		opts.TraceLimited = func(requestID string, frames []json.RawMessage) { trace.limited(w.MemberID, requestID, frames) }
		opts.Landed = func(requestID string, started bool, reason string) {
			trace.settled(w.MemberID, requestID, started, reason)
			if server := linkServer.Load(); server != nil {
				if started {
					server.Started(w.MemberID, requestID)
				} else {
					server.Dropped(w.MemberID, requestID, reason)
				}
			}
		}
		return worker.OpenActor(ctx, s, w, app, room, opts)
	}
	reserve := func(ctx context.Context, c teamup.HostCommand) (worker.WorkerRecord, error) {
		return reserveWorker(ctx, c, current.Load(), factories, b.ServiceID)
	}
	host, err := worker.NewHost(ctx, s, room, makeLoadedOrReserved, reserve, nil)
	if err != nil {
		return err
	}
	defer host.Close()
	host.EnableAsyncDispatch()
	link, err := managedlink.Listen(ctx, socket, func(ctx context.Context, f managedlink.Frame) managedlink.Frame {
		if f.Type == "hello" {
			return helloResponse(ctx, host.Link, f)
		}
		if f.Type == "joined" {
			_, _ = host.Link(ctx, f.MemberID, worker.ActorEvent{Connector: &worker.ConnectorState{Nonce: f.LaunchNonce, RoomJoined: true, Reachable: true}})
			return managedlink.Frame{}
		}
		if f.Type == "mail_waiting" {
			_, _ = host.Link(ctx, f.MemberID, worker.ActorEvent{LimitMailNonce: f.LaunchNonce})
			return managedlink.Frame{}
		}
		if f.Type == "status" {
			return managedlink.Frame{}
		}
		trace.received(f.MemberID, f.RequestID, f.BatchID)
		_, e := host.Link(ctx, f.MemberID, worker.ActorEvent{Landing: &worker.Landing{Nonce: f.LaunchNonce, RequestID: f.RequestID, Prompt: f.Prompt}})
		trace.handedOver(f.MemberID, f.RequestID, e)
		result := managedlink.Frame{Type: "land_result", RequestID: f.RequestID, ReceiptState: "queued"}
		if e != nil {
			result.ReceiptState = "refused"
			result.Reason = e.Error()
		}
		return result
	}, func(ctx context.Context, member, nonce string) {
		if _, err := host.Link(ctx, member, worker.ActorEvent{LinkLost: &worker.LinkLost{Nonce: nonce}}); err != nil && ctx.Err() == nil {
			log.Printf("Managed link closed: %s.", err)
		}
	})
	if err != nil {
		return err
	}
	defer link.Close()
	linkServer.Store(link)
	caps, _ := readAdapterCapabilities(ctx, base.Workspace, factories, nil)
	// lastRead is when each app's list was last read, and failedAt when
	// each unavailable app's capability read last failed.
	lastRead, failedAt := map[string]time.Time{}, map[string]time.Time{}
	noteCapabilities := func(report teamup.HostCapabilityReport, ids []string) {
		now := clock()
		for _, item := range report.Adapters {
			if len(ids) > 0 && !slices.Contains(ids, item.Adapter) {
				continue
			}
			if item.Available {
				lastRead[item.Adapter] = now
				delete(failedAt, item.Adapter)
			} else {
				failedAt[item.Adapter] = now
			}
		}
	}
	noteCapabilities(caps, nil)
	if err = host.Connect(ctx, caps); err != nil {
		return err
	}
	if conversationRoom != nil {
		historyCtx, stopHistory := context.WithCancel(ctx)
		historyDone := make(chan struct{})
		go func() { defer close(historyDone); conversationLoop(historyCtx, conversationRoom, s, factories, host) }()
		defer func() { stopHistory(); <-historyDone }()
	}
	if err = host.Startup(ctx, service.LaunchPurpose, current.Load().RestartDefault(), service.ServerStartedAtUS); err != nil {
		return err
	}
	if err = room.Publish(ctx, true, nil); err != nil {
		return err
	}
	heartbeat := time.NewTicker(time.Duration(b.HeartbeatIntervalMS) * time.Millisecond)
	defer heartbeat.Stop()
	// Keep native capability reads off the service loop. Only the loop applies
	// their reports, and a configuration change supersedes an in-flight read.
	type capabilityRead struct {
		report teamup.HostCapabilityReport
		ids    []string // the apps read; none means all
	}
	capabilitiesRead := make(chan capabilityRead, 1)
	// An app's list is read by one thing at a time: a capability build or a conversation-list read. What cannot start
	// waits in queuedAll (every app) or queuedIDs, and drain starts it when the running read ends.
	readingCapabilities, queuedAll := false, false
	var queuedIDs []string
	var drain func()
	readCtx, stopReads := context.WithCancel(ctx)
	var nativeReads sync.WaitGroup
	defer func() {
		stopReads()
		nativeReads.Wait()
	}()
	startCapabilityRead := func(ids []string) {
		readingCapabilities = true
		nativeReads.Add(1)
		go func() {
			defer nativeReads.Done()
			report, _ := readAdapterCapabilities(readCtx, base.Workspace, factories, ids)
			select {
			case capabilitiesRead <- capabilityRead{report, ids}:
			case <-readCtx.Done():
			}
		}()
	}
	// requestCapabilityRead rebuilds every app's report: host start, reconnect
	// and a configuration change.
	var refreshing bool
	requestCapabilityRead := func() {
		if readingCapabilities || refreshing {
			queuedAll = true
			return
		}
		startCapabilityRead(nil)
	}
	askCapabilities := func(ids []string) {
		if readingCapabilities || refreshing {
			for _, id := range ids {
				if !slices.Contains(queuedIDs, id) {
					queuedIDs = append(queuedIDs, id)
				}
			}
			return
		}
		startCapabilityRead(ids)
	}
	cursor := int64(0)
	if service.Config != nil {
		cursor = service.Config.Sequence
	}
	type streamEnd struct {
		cursor int64
		err    error
	}
	commandWake, configWake := make(chan struct{}, 1), make(chan struct{}, 1)
	candidatesWake, streamCandidatesWake := make(chan struct{}, 1), make(chan struct{}, 1)
	ended := make(chan streamEnd, 1)
	var observed atomic.Int64
	observed.Store(cursor)
	advance := func(next int64) {
		for {
			old := observed.Load()
			if next <= old || observed.CompareAndSwap(old, next) {
				return
			}
		}
	}
	streamCtx, stopStream := context.WithCancel(ctx)
	var streamDone chan struct{}
	defer func() {
		stopStream()
		if streamDone != nil {
			<-streamDone
		}
	}()
	watch := func() {
		after := observed.Load()
		streamDone = make(chan struct{})
		done := streamDone
		go func() {
			defer close(done)
			holdStreamForTest(streamCtx)
			last, e := room.WatchEvents(streamCtx, after, func(event teamup.Event) {
				advance(event.Sequence)
				if event.EventType == teamup.StreamOpenedEvent {
					// The opening counts as one wake of each kind.
					for _, wake := range []chan struct{}{commandWake, configWake, streamCandidatesWake} {
						select {
						case wake <- struct{}{}:
						default:
						}
					}
					return
				}
				if event.TargetServiceID != "" && event.TargetServiceID != b.ServiceID {
					return
				}
				var wake chan struct{}
				switch event.EventType {
				case "worker.command":
					wake = commandWake
				case "config.changed":
					wake = configWake
				case "host.candidates_requested":
					wake = candidatesWake
				default:
					return
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}, advance)
			select {
			case ended <- streamEnd{last, e}:
			case <-streamCtx.Done():
			}
		}()
	}
	watch()
	retry := time.NewTimer(time.Hour)
	if !retry.Stop() {
		<-retry.C
	}
	defer retry.Stop()
	var retryC <-chan time.Time
	delay := time.Duration(0)
	reconnect := func() error {
		next, e := room.ServiceContext(ctx)
		if e != nil {
			return e
		}
		if e = apply(next.Config); e != nil {
			return e
		}
		requestCapabilityRead()
		if e = host.Connect(ctx, caps); e != nil {
			return e
		}
		return room.Publish(ctx, true, nil)
	}
	configurationPending, capabilityReportPending := false, false
	publishCapabilities := func() {
		e := room.PutHostReport(ctx, caps)
		if e == nil {
			e = host.UpdateCapabilities(ctx, caps)
		}
		capabilityReportPending = e != nil
		if e != nil {
			log.Printf("Host capability report failed: %v", e)
		}
	}
	refreshConfiguration := func() {
		previousSections := appliedSections
		next, e := room.ServiceContext(ctx)
		if e == nil {
			e = apply(next.Config)
		}
		configurationPending = e != nil
		if e != nil {
			log.Printf("Host configuration refresh failed: %v", e)
			return
		}
		if !maps.EqualFunc(previousSections, appliedSections, slices.Equal[json.RawMessage]) {
			requestCapabilityRead()
		}
	}

	// A request retries unavailable apps before reading the available lists.
	// A stream opening or heartbeat only needs a list read.
	requested, retryUnavailable := false, false
	candidatesRead := make(chan candidateRead, 1)
	refreshInterval := func() time.Duration {
		interval, e := current.Load().CandidateRefresh()
		if e != nil {
			return 10 * time.Minute
		}
		return interval
	}
	startCandidateRead := func(report teamup.HostCapabilityReport, retryIDs, listIDs []string) {
		refreshing = true
		nativeReads.Add(1)
		go func() {
			defer nativeReads.Done()
			result := candidateRead{ids: listIDs, retryIDs: retryIDs}
			if len(retryIDs) > 0 {
				result.retried, _ = readAdapterCapabilities(readCtx, base.Workspace, factories, retryIDs)
				report = mergeCapabilities(report, result.retried)
				result.ids = availableAdapterIDs(report, func(string) bool { return true })
			}
			result.lists = readAdapterCandidates(readCtx, result.ids, factories)
			select {
			case candidatesRead <- result:
			case <-readCtx.Done():
			}
		}()
	}
	readIfNeeded := func() {
		if refreshing || readingCapabilities {
			return
		}
		// Read completion and a wake may both be ready. Fold buffered wakes into
		// this round before starting it so they cannot queue another round.
		select {
		case <-candidatesWake:
			requested, retryUnavailable = true, true
		default:
		}
		select {
		case <-streamCandidatesWake:
			requested = true
		default:
		}
		if requested {
			var retryIDs []string
			if retryUnavailable {
				for _, item := range caps.Adapters {
					if !item.Available {
						retryIDs = append(retryIDs, item.Adapter)
					}
				}
			}
			requested, retryUnavailable = false, false
			listIDs := availableAdapterIDs(caps, func(string) bool { return true })
			if len(retryIDs) > 0 || len(listIDs) > 0 {
				startCandidateRead(caps, retryIDs, listIDs)
			}
			return
		}
		interval, now := refreshInterval(), clock()
		if ids := availableAdapterIDs(caps, func(id string) bool { return now.Sub(lastRead[id]) >= interval }); len(ids) > 0 {
			startCandidateRead(caps, nil, ids)
		}
	}
	drain = func() {
		if refreshing || readingCapabilities {
			return
		}
		if queuedAll {
			queuedAll, queuedIDs = false, nil
			startCapabilityRead(nil)
			return
		}
		if len(queuedIDs) > 0 {
			// A queued retry is background: one the read that just ended covered, or whose app is up again, is dropped.
			interval, now := refreshInterval(), clock()
			var ids []string
			for _, item := range caps.Adapters {
				if !item.Available && slices.Contains(queuedIDs, item.Adapter) && now.Sub(failedAt[item.Adapter]) >= interval {
					ids = append(ids, item.Adapter)
				}
			}
			queuedIDs = nil
			if len(ids) > 0 {
				startCapabilityRead(ids)
				return
			}
		}
		readIfNeeded()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-heartbeat.C:
			if configurationPending {
				refreshConfiguration()
			} else if len(failedAt) > 0 {
				// An unavailable app is read again only when a refresh interval has passed since its failed read.
				interval, now := refreshInterval(), clock()
				var due []string
				for _, item := range caps.Adapters {
					if !item.Available && now.Sub(failedAt[item.Adapter]) >= interval {
						due = append(due, item.Adapter)
					}
				}
				if len(due) > 0 {
					askCapabilities(due)
				}
			}
			readIfNeeded()
			if capabilityReportPending || reporter.pending {
				publishCapabilities()
			}
			if err = room.Publish(ctx, true, nil); err != nil {
				log.Printf("Host heartbeat failed: %v", err)
			}
			if err = host.Heartbeat(ctx); err != nil {
				log.Printf("Host heartbeat failed: %v", err)
			}
		case got := <-capabilitiesRead:
			readingCapabilities = false
			if queuedAll {
				// A configuration change superseded this read.
				drain()
				continue
			}
			noteCapabilities(got.report, got.ids)
			if len(got.ids) == 0 {
				caps = got.report
			} else {
				caps = mergeCapabilities(caps, got.report)
			}
			publishCapabilities()
			drain()
		case got := <-candidatesRead:
			refreshing = false
			previous := caps
			if len(got.retryIDs) > 0 {
				if queuedAll {
					// Configuration changed during this round. Rebuild before retrying the request.
					requested, retryUnavailable = true, true
					drain()
					continue
				}
				noteCapabilities(got.retried, got.retryIDs)
				caps = mergeCapabilities(caps, got.retried)
			}
			now := clock()
			for _, id := range got.ids {
				lastRead[id] = now
			}
			changed := applyCandidateRead(&caps, got.lists)
			if len(got.retryIDs) > 0 {
				changed = !reflect.DeepEqual(previous, caps)
			}
			if changed {
				publishCapabilities()
			}
			drain()
		case <-candidatesWake:
			requested, retryUnavailable = true, true
			readIfNeeded()
		case <-streamCandidatesWake:
			requested = true
			readIfNeeded()
		case <-commandWake:
			if err = host.Fetch(ctx); err != nil {
				log.Printf("Host command fetch failed: %v", err)
			}
		case <-configWake:
			refreshConfiguration()
		case end := <-ended:
			if ctx.Err() != nil {
				return nil
			}
			advance(end.cursor)
			if end.err != nil {
				log.Printf("Host event connection lost: %v", end.err)
			}
			if delay == 0 {
				delay = time.Second
			} else {
				delay *= 2
				if delay > 30*time.Second {
					delay = 30 * time.Second
				}
			}
			retry.Reset(delay)
			retryC = retry.C
		case <-retryC:
			retryC = nil
			if err = reconnect(); err != nil {
				log.Printf("Host reconnect failed: %v", err)
				retry.Reset(delay)
				retryC = retry.C
				continue
			}
			delay = 0
			watch()
		}
	}
}

func reserveWorker(ctx context.Context, c teamup.HostCommand, d *config.Document, factories map[string]Factory, host string) (worker.WorkerRecord, error) {
	var args struct {
		Host, Template, Adapter, Conversation, Folder, Model string
		Effort                                               *string
		Autocompact                                          json.RawMessage `json:"autocompact"`
	}
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return worker.WorkerRecord{}, err
	}
	p, ok := d.Profiles[args.Template]
	if !ok {
		return worker.WorkerRecord{}, worker.Refuse(fmt.Sprintf("Unknown template: %s.", args.Template))
	}
	if args.Host != host {
		return worker.WorkerRecord{}, worker.Refuse(fmt.Sprintf("Unknown host: %s.", args.Host))
	}
	factory, ok := factories[p.Adapter]
	if !ok {
		return worker.WorkerRecord{}, worker.Refuse("This host can't run that app.")
	}
	app := factory()
	if app.ID() != p.Adapter || args.Adapter != "" && args.Adapter != p.Adapter {
		return worker.WorkerRecord{}, worker.Refuse("This host can't run that app.")
	}
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	caps, err := app.Capabilities(probe)
	if err == nil {
		err = probe.Err()
	}
	cancel()
	if err != nil {
		log.Printf("Couldn't read %s's models: %v", appName(p.Adapter), err)
		return worker.WorkerRecord{}, worker.Refuse(worker.ModelReadRefusal(appName(p.Adapter), err))
	}
	limit, err := worker.ValidateAutocompact(caps, appName(p.Adapter), args.Autocompact)
	if err != nil {
		return worker.WorkerRecord{}, worker.Refuse(err.Error())
	}
	if c.Kind == "create" {
		if err = worker.ValidateModel(caps, appName(p.Adapter), args.Model, args.Effort); err != nil {
			var unoffered *worker.UnofferedModelError
			if errors.As(err, &unoffered) {
				return worker.WorkerRecord{}, worker.Fail(err.Error())
			}
			return worker.WorkerRecord{}, worker.Refuse(err.Error())
		}
		f, err := os.Open(args.Folder)
		if err == nil {
			info, e := f.Stat()
			if e != nil || !info.IsDir() || !filepath.IsAbs(args.Folder) {
				err = errors.New("not an absolute directory")
			} else {
				_, err = f.Readdirnames(1)
				if errors.Is(err, io.EOF) {
					err = nil
				}
			}
			f.Close()
		}
		if err != nil {
			return worker.WorkerRecord{}, worker.Refuse(fmt.Sprintf("The folder %s doesn't exist on the machine that runs this agent.", args.Folder))
		}

	} else {
		subject, folder, err := app.Adopt(ctx, args.Conversation)
		_ = subject
		if err != nil {
			return worker.WorkerRecord{}, worker.Fail(fmt.Sprintf("That conversation can't be opened in %s.", appName(p.Adapter)))
		}
		args.Folder = folder
		args.Model = ""
		args.Effort = nil
	}
	now := time.Now().UTC().UnixMicro()
	var model *string
	if c.Kind == "create" {
		model = &args.Model
	}
	return worker.WorkerRecord{MemberID: c.MemberID, Adapter: p.Adapter, Folder: args.Folder, Autocompact: limit, TemplateID: args.Template, TemplateJSON: append(json.RawMessage(nil), d.Templates[args.Template]...), Model: model, Effort: args.Effort, RunSwitch: "run", State: "starting", CreatedAtUS: now, UpdatedAtUS: now}, nil
}
func capabilityReport(id string, c adapter.Capabilities) teamup.AdapterCapabilities {
	a := teamup.AdapterCapabilities{Available: true, Adapter: id, Capabilities: teamup.ActionCapabilities{Compact: c.Compact, StopTask: c.AbortTurn, ChangeModel: c.ChangeModel}, Models: []teamup.WorkerModelChoice{}, DefaultModel: c.DefaultModel, DefaultEffort: c.DefaultEffort, RemoveOptions: c.RemoveOptions, Candidates: []teamup.WorkerCandidate{}}
	for _, m := range c.Models {
		a.Models = append(a.Models, teamup.WorkerModelChoice{Model: m.Model, Efforts: append([]string{}, m.Efforts...)})
	}
	for _, v := range c.Candidates {
		a.Candidates = append(a.Candidates, teamup.WorkerCandidate{Conversation: v.Conversation, Title: v.Title, Folder: v.Folder})
	}
	if c.Autocompact != nil {
		a.Autocompact = &teamup.AutocompactRange{Min: c.Autocompact.Min, Max: c.Autocompact.Max}
	}
	return a
}
func claudeConfigDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

func helloResponse(ctx context.Context, link func(context.Context, string, worker.ActorEvent) (worker.ActorView, error), f managedlink.Frame) managedlink.Frame {
	v, e := link(ctx, f.MemberID, worker.ActorEvent{})
	if errors.Is(e, worker.ErrUnknownMember) {
		return managedlink.Frame{Type: "refused", Reason: "unknown_member"}
	}
	if e != nil {
		log.Printf("Managed link closed: %v.", e)
		return managedlink.Frame{}
	}
	if v.Worker.LaunchNonce == nil || *v.Worker.LaunchNonce != f.LaunchNonce {
		log.Print("Managed link refused: stale launch.")
		return managedlink.Frame{Type: "refused", Reason: "stale_launch"}
	}
	return managedlink.Frame{Type: "welcome", Protocol: 1}
}

func appName(id string) string {
	switch id {
	case config.ClaudeAdapterID:
		return "Claude Code"
	case config.CodexAdapterID:
		return "Codex"
	case config.CopilotAdapterID:
		return "Copilot"
	case config.OpenCodeAdapterID:
		return "OpenCode"
	case config.AntigravityAdapterID:
		return "Antigravity"
	}
	return id
}

// readAdapterCapabilities builds a fresh report; a native failure is local to its adapter.
// With ids it reads only those apps (an unavailable app's retry); without, every app.
func readAdapterCapabilities(ctx context.Context, folder string, factories map[string]Factory, only []string) (teamup.HostCapabilityReport, bool) {
	report := teamup.HostCapabilityReport{DefaultFolder: folder, Adapters: []teamup.AdapterCapabilities{}}
	ids := make([]string, 0, len(factories))
	for id := range factories {
		if len(only) == 0 || slices.Contains(only, id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	pending := false
	for _, id := range ids {
		app := factories[id]()
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		caps, err := app.Capabilities(probe)
		if probeErr := probe.Err(); probeErr != nil {
			err = probeErr
		}
		cancel()
		if err != nil {
			pending = true
			log.Printf("Couldn't read %s's models: %v", appName(id), err)
			item := capabilityReport(id, app.Static())
			item.Available = false
			if errors.Is(err, adapter.ErrSignedOut) {
				item.UnavailableReason = worker.SignedOutMessage(appName(id))
			} else {
				item.UnavailableReason = fmt.Sprintf("Couldn't read %s's models. Try again in a moment.", appName(id))
			}
			item.Models = []teamup.WorkerModelChoice{}
			report.Adapters = append(report.Adapters, item)
		} else {
			report.Adapters = append(report.Adapters, capabilityReport(id, caps))
		}
	}
	return report, pending
}
func readAdapterCandidates(ctx context.Context, adapters []string, factories map[string]Factory) map[string][]adapter.Candidate {
	var mu sync.Mutex
	var reads sync.WaitGroup
	got := make(map[string][]adapter.Candidate)
	for _, id := range adapters {
		reads.Add(1)
		go func() {
			defer reads.Done()
			probe, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			candidates, err := factories[id]().Candidates(probe)
			if err == nil {
				err = probe.Err()
			}
			if err != nil {
				log.Printf("Couldn't read %s's conversations: %v", appName(id), err)
				return
			}
			mu.Lock()
			got[id] = candidates
			mu.Unlock()
		}()
	}
	reads.Wait()
	return got
}

func applyCandidateRead(report *teamup.HostCapabilityReport, got map[string][]adapter.Candidate) bool {
	changed := false
	for i := range report.Adapters {
		item := &report.Adapters[i]
		candidates, ok := got[item.Adapter]
		if !ok || !item.Available {
			continue
		}
		next := capabilityReport(item.Adapter, adapter.Capabilities{Candidates: candidates}).Candidates
		if !reflect.DeepEqual(item.Candidates, next) {
			item.Candidates = next
			changed = true
		}
	}
	return changed
}

func availableAdapterIDs(report teamup.HostCapabilityReport, include func(string) bool) []string {
	var ids []string
	for _, item := range report.Adapters {
		if item.Available && include(item.Adapter) {
			ids = append(ids, item.Adapter)
		}
	}
	return ids
}

// candidateRead contains the capability retries and successful lists from one round.
type candidateRead struct {
	ids      []string
	lists    map[string][]adapter.Candidate
	retryIDs []string
	retried  teamup.HostCapabilityReport
}

// mergeCapabilities replaces the apps of fresh in current, keeping the order of current.
func mergeCapabilities(current, fresh teamup.HostCapabilityReport) teamup.HostCapabilityReport {
	merged := current
	merged.Adapters = append([]teamup.AdapterCapabilities(nil), current.Adapters...)
	for _, item := range fresh.Adapters {
		replaced := false
		for i := range merged.Adapters {
			if merged.Adapters[i].Adapter == item.Adapter {
				merged.Adapters[i], replaced = item, true
			}
		}
		if !replaced {
			merged.Adapters = append(merged.Adapters, item)
		}
	}
	sort.Slice(merged.Adapters, func(i, j int) bool { return merged.Adapters[i].Adapter < merged.Adapters[j].Adapter })
	return merged
}

// maxCandidates is the current max_candidates setting.
func maxCandidates(d *config.Document) int {
	value, _ := d.MaxCandidates()
	return value
}

// holdStreamForTest is a test seam: when TEAMUP_ENABLE_TEST_COMMANDS=1 and
// TEAMUP_TEST_HOLD_HOST_STREAM names a path, the host waits, checking every
// 50 ms, while a file exists there before it opens its event stream. Without
// both variables it never checks.
func holdStreamForTest(ctx context.Context) {
	path := os.Getenv("TEAMUP_TEST_HOLD_HOST_STREAM")
	if os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") != "1" || path == "" {
		return
	}
	for {
		if _, err := os.Stat(path); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}
