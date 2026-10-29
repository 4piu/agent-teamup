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
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudedriver"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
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

func Run(ctx context.Context, b teamup.Bootstrap, room Client) error { return run(ctx, b, room, nil) }

func run(ctx context.Context, b teamup.Bootstrap, room Client, factory Factory) (runErr error) {
	base, err := config.Base(b.DataPath)
	if err != nil {
		return err
	}
	var current atomic.Pointer[config.Document]
	apply := func(c *teamup.PluginConfig) error {
		var templates, plugin json.RawMessage
		if c != nil {
			templates = c.Sections["templates"]
			plugin = c.Sections["plugin"]
		}
		d, e := base.WithSections(templates, plugin)
		if e != nil {
			return e
		}
		current.Store(&d)
		return nil
	}
	service, err := room.ServiceContext(ctx)
	if err != nil {
		return err
	}
	if err = apply(service.Config); err != nil {
		return err
	}
	if factory == nil {
		factory = func() adapter.Adapter {
			d := current.Load()
			binary := d.ClaudeBinary
			if binary == "" {
				binary = "claude"
			}
			return &claudeadapter.Adapter{Executable: binary, ConfigDir: claudeConfigDir(), Project: d.Workspace}
		}
	}
	s, err := worker.OpenHostStore(ctx, filepath.Join(base.Workspace, ".teamup", "data", "host", b.ServiceID+".sqlite3"), b.ProjectID, b.ServiceID)
	if err != nil {
		return err
	}
	defer s.Close()
	socket := filepath.Join(base.Workspace, ".teamup", "runtime", "host-link.sock")
	makeLoadedOrReserved := func(ctx context.Context, w worker.WorkerRecord) (*worker.Actor, error) {
		app := factory()
		if app.ID() != w.Adapter {
			return nil, fmt.Errorf("Unknown app: %s.", w.Adapter)
		}
		opts := worker.ActorOptions{AppName: "Claude Code", Log: func(s string) { log.Print(s) }, JoinTimeout: func() time.Duration { v, _ := current.Load().WorkerStartTimeout(); return v }, RecoveryWarning: func() time.Duration { v, _ := current.Load().RecoveryWarning(); return v }, Environment: func(member, nonce string) []string {
			if a, ok := app.(*claudeadapter.Adapter); ok {
				a.Executable = current.Load().ClaudeBinary
				if a.Executable == "" {
					a.Executable = "claude"
				}
			}
			return append(os.Environ(), "TEAMUP_MANAGED_LINK="+socket, "TEAMUP_MANAGED_MEMBER="+member, "TEAMUP_MANAGED_NONCE="+nonce)
		}}
		return worker.OpenActor(ctx, s, w, app, room, opts)
	}
	reserve := func(ctx context.Context, c teamup.HostCommand) (worker.WorkerRecord, error) {
		return reserveWorker(ctx, c, current.Load(), factory, b.ServiceID)
	}
	host, err := worker.NewHost(ctx, s, room, makeLoadedOrReserved, reserve, nil)
	if err != nil {
		return err
	}
	defer host.Close()
	host.EnableAsyncDispatch()
	link, err := claudedriver.Listen(ctx, socket, func(ctx context.Context, f claudedriver.Frame) claudedriver.Frame {
		if f.Type == "hello" {
			return helloResponse(ctx, host.Link, f)
		}
		if f.Type == "joined" {
			_, _ = host.Link(ctx, f.MemberID, worker.ActorEvent{Connector: &worker.ConnectorState{Nonce: f.LaunchNonce, RoomJoined: true, Reachable: true}})
			return claudedriver.Frame{}
		}
		if f.Type == "status" {
			return claudedriver.Frame{}
		}
		_, e := host.Link(ctx, f.MemberID, worker.ActorEvent{Landing: &worker.Landing{Nonce: f.LaunchNonce, RequestID: f.RequestID, Prompt: f.Prompt}})
		result := claudedriver.Frame{Type: "land_result", RequestID: f.RequestID, ReceiptState: "queued"}
		if e != nil {
			result.ReceiptState = "refused"
			result.Reason = e.Error()
		}
		return result
	})
	if err != nil {
		return err
	}
	defer link.Close()
	capability := func() (teamup.HostCapabilityReport, error) {
		probe, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		caps, e := factory().Capabilities(probe)
		if e == nil {
			e = probe.Err()
		}
		if e != nil {
			return teamup.HostCapabilityReport{}, e
		}
		return capabilityReport(caps, base.Workspace), nil
	}
	caps := teamup.HostCapabilityReport{DefaultFolder: base.Workspace, Adapters: []teamup.AdapterCapabilities{}}
	haveCaps, capabilityPending := false, false
	readCapabilities := func() bool {
		next, e := capability()
		capabilityPending = e != nil
		if e != nil {
			suffix := "Creating Claude Code workers is unavailable until it works."
			if haveCaps {
				suffix = "Keeping the previous list."
			}
			log.Printf("Couldn't read Claude Code's models: %v. %s", e, suffix)
			return false
		}
		caps, haveCaps = next, true
		return true
	}
	readCapabilities()
	if err = host.Connect(ctx, caps); err != nil {
		return err
	}
	if err = host.Startup(ctx, service.LaunchPurpose, current.Load().RestartDefault()); err != nil {
		return err
	}
	if err = room.Publish(ctx, true, nil); err != nil {
		return err
	}
	heartbeat := time.NewTicker(time.Duration(b.HeartbeatIntervalMS) * time.Millisecond)
	defer heartbeat.Stop()
	cursor := int64(0)
	if service.Config != nil {
		cursor = service.Config.Sequence
	}
	type streamEnd struct {
		cursor int64
		err    error
	}
	commandWake, configWake := make(chan struct{}, 1), make(chan struct{}, 1)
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
			last, e := room.WatchEvents(streamCtx, after, func(event teamup.Event) {
				advance(event.Sequence)
				if event.TargetServiceID != "" && event.TargetServiceID != b.ServiceID {
					return
				}
				var wake chan struct{}
				switch event.EventType {
				case "worker.command":
					wake = commandWake
				case "config.changed":
					wake = configWake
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
		readCapabilities()
		if e = host.Connect(ctx, caps); e != nil {
			return e
		}
		return room.Publish(ctx, true, nil)
	}
	configurationPending, capabilityReportPending := false, false
	publishCapabilities := func() {
		e := room.PutHostReport(ctx, caps)
		capabilityReportPending = e != nil
		if e != nil {
			log.Printf("Host capability report failed: %v", e)
		}
	}
	refreshConfiguration := func() {
		next, e := room.ServiceContext(ctx)
		if e == nil {
			e = apply(next.Config)
		}
		configurationPending = e != nil
		if e != nil {
			log.Printf("Host configuration refresh failed: %v", e)
			return
		}
		if readCapabilities() {
			publishCapabilities()
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-heartbeat.C:
			if configurationPending {
				refreshConfiguration()
			} else if capabilityPending {
				if readCapabilities() {
					publishCapabilities()
				}
			} else if capabilityReportPending {
				publishCapabilities()
			}
			if err = room.Publish(ctx, true, nil); err != nil {
				log.Printf("Host heartbeat failed: %v", err)
			}
			if err = host.Heartbeat(ctx); err != nil {
				log.Printf("Host heartbeat failed: %v", err)
			}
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

func reserveWorker(ctx context.Context, c teamup.HostCommand, d *config.Document, factory Factory, host string) (worker.WorkerRecord, error) {
	var args struct {
		Host, Template, Adapter, Conversation, Folder, Model string
		Effort                                               *string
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
	app := factory()
	if app.ID() != p.Adapter || args.Adapter != "" && args.Adapter != p.Adapter {
		return worker.WorkerRecord{}, worker.Refuse(fmt.Sprintf("Unknown app: %s.", p.Adapter))
	}
	if c.Kind == "create" {
		caps, err := app.Capabilities(ctx)
		if err != nil {
			return worker.WorkerRecord{}, err
		}
		if err = worker.ValidateModel(caps, "Claude Code", args.Model, args.Effort); err != nil {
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
			return worker.WorkerRecord{}, worker.Refuse(fmt.Sprintf("The folder %s doesn't exist on %s.", args.Folder, host))
		}

	} else {
		subject, folder, err := app.Adopt(ctx, args.Conversation)
		_ = subject
		if err != nil {
			return worker.WorkerRecord{}, worker.Fail(fmt.Sprintf("The conversation %s can't be opened.", args.Conversation))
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
	return worker.WorkerRecord{MemberID: c.MemberID, Adapter: p.Adapter, Folder: args.Folder, TemplateID: args.Template, TemplateJSON: append(json.RawMessage(nil), d.Templates[args.Template]...), Model: model, Effort: args.Effort, RunSwitch: "run", State: "starting", CreatedAtUS: now, UpdatedAtUS: now}, nil
}
func capabilityReport(c adapter.Capabilities, folder string) teamup.HostCapabilityReport {
	a := teamup.AdapterCapabilities{Adapter: "claude-stream-json", Models: []teamup.WorkerModelChoice{}, DefaultModel: c.DefaultModel, DefaultEffort: c.DefaultEffort, RemoveOptions: c.RemoveOptions, Candidates: []teamup.WorkerCandidate{}}
	for _, m := range c.Models {
		a.Models = append(a.Models, teamup.WorkerModelChoice{Model: m.Model, Efforts: append([]string{}, m.Efforts...)})
	}
	for _, v := range c.Candidates {
		a.Candidates = append(a.Candidates, teamup.WorkerCandidate{Conversation: v.Conversation, Title: v.Title, Folder: v.Folder})
	}
	return teamup.HostCapabilityReport{DefaultFolder: folder, Adapters: []teamup.AdapterCapabilities{a}}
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

func helloResponse(ctx context.Context, link func(context.Context, string, worker.ActorEvent) (worker.ActorView, error), f claudedriver.Frame) claudedriver.Frame {
	v, e := link(ctx, f.MemberID, worker.ActorEvent{})
	if errors.Is(e, worker.ErrUnknownMember) {
		return claudedriver.Frame{Type: "refused", Reason: "unknown_member"}
	}
	if e != nil {
		log.Printf("Managed link closed: %v.", e)
		return claudedriver.Frame{}
	}
	if v.Worker.LaunchNonce == nil || *v.Worker.LaunchNonce != f.LaunchNonce {
		log.Print("Managed link refused: stale launch.")
		return claudedriver.Frame{Type: "refused", Reason: "stale_launch"}
	}
	return claudedriver.Frame{Type: "welcome", Protocol: 1}
}
