package webui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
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
	writeStartup(output, instance.host, launchURL)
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
	return errors.Join(runErr, instance.shutdown())
}

// writeStartup tells the user where the Web UI is and how to reach it. The
// sign-in link carries a one-time secret; after it is used, reloading the
// same tab keeps working through its session cookie.
func writeStartup(output io.Writer, host, launchURL string) {
	_, port, _ := net.SplitHostPort(host)
	_, _ = fmt.Fprintf(output, `Teamup Web UI is running on http://%s (loopback only).
Sign-in link (one use): %s
On a remote machine (SSH, VS Code Remote), forward port %s and open the link as 127.0.0.1:%s; other host names are refused.
Press Ctrl-C to stop.
`, host, launchURL, port, port)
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
