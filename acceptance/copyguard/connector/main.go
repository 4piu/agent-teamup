//go:build acceptance

// A model-free test connector using the production connector discovery path.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	r, err := localroom.New(ctx, localroom.Options{ProjectRoot: os.Args[1],
		Profile: connectorchat.Profile{AdapterID: "copyguard-test", AdapterVersion: "1", SubjectNamespace: "copyguard-test", DisplayPrefix: "COPYGUARD", Description: "Scratch acceptance connector"},
		Subject: "copyguard-scratch-subject", RequestTimeout: time.Second})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = r.Close(context.Background())
}
