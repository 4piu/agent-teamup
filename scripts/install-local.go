//go:build ignore

// This source-checkout helper preserves the existing development installer.
// The standalone manager calls the same installation implementation directly.
package main

import (
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/coreinstall"
)

func main() {
	if err := coreinstall.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "teamup-installer:", err)
		os.Exit(1)
	}
}
