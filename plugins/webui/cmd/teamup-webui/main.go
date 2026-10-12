package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	webui "github.com/4piu/agent-teamup/plugins/webui"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "teamup-webui does not accept arguments")
		os.Exit(2)
	}
	bootstrap, err := webui.ReadInheritedClientBootstrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := webui.Run(ctx, bootstrap, webui.Options{Output: os.Stdout, Wake: webui.ProjectServerWaker(bootstrap.ProjectRoot)}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
