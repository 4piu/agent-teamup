//go:build acceptance

// fake-link-connector stands in for a managed connector that exits before it
// joins (LINKLOST A-5): it opens the managed link, sends hello, reads the
// host's welcome and exits without attaching. No model, no room connection.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

func main() {
	conn, err := net.Dial("unix", os.Getenv("TEAMUP_MANAGED_LINK"))
	if err != nil {
		os.Exit(1)
	}
	hello, _ := json.Marshal(map[string]any{"type": "hello", "protocol": 1, "member_id": os.Getenv("TEAMUP_MANAGED_MEMBER"), "launch_nonce": os.Getenv("TEAMUP_MANAGED_NONCE")})
	if _, err := conn.Write(append(hello, '\n')); err != nil {
		os.Exit(1)
	}
	welcome, _ := bufio.NewReader(conn).ReadString('\n')
	// The record lets a case prove its precondition: the host welcomed this link.
	self, _ := os.Executable()
	_ = os.WriteFile(filepath.Join(filepath.Dir(self), "records", fmt.Sprintf("fakeconn-%d.json", os.Getpid())), []byte(welcome), 0o600)
	_ = conn.Close()
}
