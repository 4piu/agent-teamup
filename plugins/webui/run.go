package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

// Run starts one foreground Web UI server and blocks until ctx is cancelled
// (Ctrl-C), the server is explicitly stopped, or serving fails. It never stops
// on its own: a browser that cannot be opened, or a closed tab, leaves it
// running so the printed address can be opened by hand.
func Run(ctx context.Context, bootstrap ClientBootstrap, options Options) error {
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		return err
	}
	serveErrors, err := instance.start(func() (net.Listener, error) { return instance.bindConfigured(ctx) })
	if err != nil {
		return err
	}
	writeStartup(instance)
	opener := options.OpenBrowser
	if opener == nil {
		opener = openBrowser
	}
	openerContext, cancelOpener := context.WithCancel(ctx)
	openerDone := make(chan error, 1)
	go func() { openerDone <- opener(openerContext, instance.publicAddress) }()

	var runErr error
	running := true
	for running {
		select {
		case openerErr := <-openerDone:
			openerDone = nil
			if openerErr != nil && ctx.Err() == nil {
				instance.notice("Could not open a browser automatically; open the address above.")
			}
		case <-ctx.Done():
			running = false
		case <-instance.stop:
			running = false
		case runErr = <-serveErrors:
			if runErr != nil {
				runErr = fmt.Errorf("serve Web UI: %w", runErr)
			}
			running = false
		}
	}
	cancelOpener()
	instance.endStatus()
	instance.notice("Stopping the Web UI: closing browser connections and the room session...")
	err = errors.Join(runErr, instance.shutdown())
	if err != nil {
		instance.notice("Web UI stopped with an error: %v", err)
	} else {
		instance.notice("Web UI stopped.")
	}
	return err
}

// writeStartup tells the user where the Web UI is, how a new browser pairs,
// and what the address does not protect. The pairing code is the status line.
func writeStartup(instance *launcher) {
	if instance.public != nil {
		instance.notice("Teamup Web UI is listening on %s and served at %s.", instance.listen, instance.publicAddress)
	} else {
		instance.notice("Teamup Web UI is listening on %s.", instance.listen)
	}
	instance.notice("A new browser pairs with the current code shown below; paired browsers return without one.")
	explicit, scheme := instance.accessOptions()
	for _, line := range webserver.AccessLines(instance.listen, explicit, scheme) {
		instance.notice("%s", line)
	}
	instance.notice("Press Ctrl-C to stop.")
	if instance.public == nil {
		addresses := webserver.ListenerAddresses(instance.listen)
		if len(addresses) > 1 {
			instance.notice("From another machine: %s", strings.Join(addresses[1:], ", "))
		}
	}
	instance.printPairingStatus(true)
}

func (launcher *launcher) accessOptions() (explicit bool, publicScheme string) {
	if launcher.public != nil {
		publicScheme = launcher.public.scheme
	}
	explicit = launcher.options.Listen != "" || !launcher.listener.Addr().(*net.TCPAddr).IP.IsLoopback()
	return explicit, publicScheme
}

// ProjectServerWaker starts the project's on-demand server through the
// project-local core, as any Teamup use would ("server ensure" reuses a
// running server and records one use). It is bounded by ctx.
func ProjectServerWaker(projectRoot string) func(context.Context) error {
	name := "teamup-core"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	core := filepath.Join(projectRoot, ".teamup", "programs", "core", name)
	return func(ctx context.Context) error {
		command := exec.CommandContext(ctx, core, "server", "ensure")
		command.Dir = projectRoot
		var stderr bytes.Buffer
		command.Stderr = &stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("%s server ensure: %w: %s", core, err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
}

func openBrowser(ctx context.Context, target string) error {
	if os.Getenv("TEAMUP_WEBUI_NO_BROWSER") == "1" {
		return nil
	}
	return webserver.OpenBrowser(ctx, target)
}
