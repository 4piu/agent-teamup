package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Run starts one foreground, loopback-only browser client and blocks until ctx
// is cancelled (Ctrl-C), the client is explicitly stopped, or serving fails.
// It never stops on its own: a browser that cannot be opened, or a closed
// tab, leaves it running so the printed link can be opened by hand.
func Run(ctx context.Context, bootstrap ClientBootstrap, options Options) error {
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		return err
	}
	launchURL, serveErrors, err := instance.start()
	if err != nil {
		return err
	}
	output := options.Output
	if output == nil {
		output = io.Discard
	}
	writeStartup(output, instance, launchURL)
	opener := options.OpenBrowser
	if opener == nil {
		opener = openBrowser
	}
	openerContext, cancelOpener := context.WithCancel(ctx)
	openerDone := make(chan error, 1)
	go func() { openerDone <- opener(openerContext, launchURL) }()

	var runErr error
	running := true
	for running {
		select {
		case openerErr := <-openerDone:
			openerDone = nil
			if openerErr != nil && ctx.Err() == nil {
				_, _ = fmt.Fprintln(output, "Could not open a browser automatically; open the sign-in link above.")
			}
		case <-ctx.Done():
			running = false
		case <-instance.stop:
			running = false
		case runErr = <-serveErrors:
			if runErr != nil {
				runErr = fmt.Errorf("serve local Web UI: %w", runErr)
			}
			running = false
		}
	}
	cancelOpener()
	_, _ = fmt.Fprintln(output, "Stopping the Web UI: closing browser connections and the room session...")
	err = errors.Join(runErr, instance.shutdown())
	if err != nil {
		_, _ = fmt.Fprintf(output, "Web UI stopped with an error: %v\n", err)
	} else {
		_, _ = fmt.Fprintln(output, "Web UI stopped.")
	}
	return err
}

// writeStartup tells the user where the Web UI is and how to reach it. The
// sign-in link carries a one-time secret; after it is used, reloading the
// same tab keeps working through its session cookie.
func writeStartup(output io.Writer, instance *launcher, launchURL string) {
	_, _ = fmt.Fprintf(output, "Teamup Web UI is listening on %s.\nSign-in link (one use): %s\n", instance.listen, launchURL)
	switch {
	case !instance.loopback:
		_, _ = fmt.Fprintf(output, "Warning: %s is not a loopback address. Anyone who can reach port %s can open this Web UI over plain HTTP; the sign-in link is its only protection.\n", instance.listen, instance.port)
		if instance.anyHost {
			_, _ = fmt.Fprintln(output, "It accepts any host name: from another machine, use this machine's address in the link.")
		}
	case instance.options.Listen == "":
		_, _ = fmt.Fprintf(output, "On a remote machine (SSH, VS Code Remote), forward port %s and open the link as 127.0.0.1:%s; other host names are refused. Use --listen HOST:PORT to choose the address.\n", instance.port, instance.port)
	}
	_, _ = fmt.Fprintln(output, "Press Ctrl-C to stop.")
}

// ProjectServerWaker starts the project's on-demand server through the
// project-local core, as any Teamup use would ("server ensure" reuses a
// running server and records one use). It is bounded by ctx.
func ProjectServerWaker(projectRoot string) func(context.Context) error {
	core := filepath.Join(projectRoot, ".teamup", "bin", "teamup-core")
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
	command := exec.CommandContext(ctx, "xdg-open", target)
	command.Stdin = nil
	command.Stdout = nil
	command.Stderr = nil
	return command.Run()
}
