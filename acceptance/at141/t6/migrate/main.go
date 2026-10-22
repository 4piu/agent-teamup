// Command migrate applies pending room migrations by hand, as the live install does (production refuses an older
// format by design), then checks a production open. Tester-owned helper for AT-141 T-6.
// Usage: migrate <room-id> <path-to-room.sqlite3>
package main

import (
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/storage"
)

func main() {
	store, err := storage.OpenWithOptions(os.Args[1], os.Args[2], storage.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	_ = store.Close()
	if store, err = storage.Open(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "production open:", err)
		os.Exit(1)
	}
	_ = store.Close()
}
