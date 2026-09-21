package webui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// Run starts one foreground, loopback-only browser client and blocks until its
// lifecycle ends or ctx is cancelled.
func Run(ctx context.Context, bootstrap ClientBootstrap, options Options) error {
	instance, err := newLauncher(bootstrap, options)
	if err != nil {
		return err
	}
	launchURL, serveErrors, err := instance.start()
	if err != nil {
		return err
	}
	opener := options.OpenBrowser
	if opener == nil {
		opener = openBrowser
	}
	if err := opener(ctx, launchURL); err != nil {
		_ = instance.shutdown()
		return errors.New("could not open the local browser")
	}

	var runErr error
	select {
	case <-ctx.Done():
	case <-instance.stop:
	case runErr = <-serveErrors:
		if runErr != nil {
			runErr = fmt.Errorf("serve local Web UI: %w", runErr)
		}
	}
	return errors.Join(runErr, instance.shutdown())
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
