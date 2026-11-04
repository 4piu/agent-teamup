//go:build acceptance

// Opens an owned native Claude conversation without submitting a model turn.
package main

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"os"
	"time"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n, e := claude.Launch(ctx, claude.LaunchOptions{Executable: os.Args[1], Directory: os.Args[2], ExpectedSessionID: os.Args[3], Args: []string{"--print", "--verbose", "--input-format", "stream-json", "--output-format", "stream-json", "--resume", os.Args[3]}, CloseGrace: 5 * time.Second})
	if e != nil {
		panic(e)
	}
	defer n.Close(context.Background())
	if _, e = n.ListModels(ctx); e != nil {
		panic(e)
	}
	if _, e = n.GetAppliedSettings(ctx); e != nil {
		panic(e)
	}
	json.NewEncoder(os.Stdout).Encode(map[string]any{"opened": os.Args[3], "model_turns": 0})
}
