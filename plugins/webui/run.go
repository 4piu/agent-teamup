package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	serveErrors, err := instance.start()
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
	switch {
	case instance.public == nil && !instance.loopback:
		instance.notice("Warning: %s is not a loopback address and serves plain HTTP. Anyone on the network path can read or alter traffic, including pairing codes and browser credentials.", instance.listen)
		if instance.anyHost {
			instance.notice("It accepts any host name on port %s: from another machine, use this machine's address.", instance.port)
		}
	case instance.public == nil && instance.options.Listen == "":
		instance.notice("On a remote machine (SSH, VS Code Remote), forward port %s and open 127.0.0.1:%s; other host names are refused. This project's default port is saved and reused after a restart.", instance.port, instance.port)
	case instance.public != nil && instance.public.scheme == "http":
		instance.notice("Warning: the public address uses plain HTTP. Anyone on the network path can read or alter traffic, including pairing codes and browser credentials.")
	}
	instance.notice("Press Ctrl-C to stop.")
	instance.printPairingStatus(true)
}

// ProjectServerWaker starts the project's on-demand server through the
// project-local core, as any Teamup use would ("server ensure" reuses a
// running server and records one use). It is bounded by ctx.
func ProjectServerWaker(projectRoot string) func(context.Context) error {
	core := filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core")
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
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	command := exec.CommandContext(ctx, opener, target)
	command.Stdin = nil
	command.Stdout = nil
	command.Stderr = nil
	return command.Run()
}
