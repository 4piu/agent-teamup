// Tester driver: the reviewed launcher with its exported clock seam.
package main

import (
	"context"
	"fmt"
	webui "github.com/4piu/agent-teamup/plugins/webui"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	b, e := webui.ReadInheritedClientBootstrap()
	if e != nil {
		panic(e)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	o := webui.Options{Output: os.Stdout, Wake: webui.ProjectServerWaker(b.ProjectRoot), Now: func() time.Time {
		v, _ := os.ReadFile(filepath.Join(b.ProjectRoot, "..", "clock"))
		n, _ := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
		return time.Now().Add(time.Duration(n) * time.Second)
	}}
	if e = webui.Run(ctx, b, o); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
