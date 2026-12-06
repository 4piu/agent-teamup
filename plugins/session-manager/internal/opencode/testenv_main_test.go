package opencode

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"testing"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if path := os.Getenv("TEAMUP_TEST_OBSERVED"); path != "" {
		if !slices.Equal(os.Args[1:], []string{"serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0"}) {
			os.Exit(2)
		}
		pwd, err := os.Getwd()
		if err != nil {
			os.Exit(3)
		}
		data, _ := json.Marshal(map[string]any{"pwd": pwd, "password": os.Getenv("OPENCODE_PASSWORD") != "", "legacy": os.Getenv("OPENCODE_SERVER_PASSWORD") != "", "pid": os.Getpid()})
		if err := os.WriteFile(path, data, 0600); err != nil {
			os.Exit(4)
		}
		fmt.Println(`{"url":"http://127.0.0.1:43123"}`)
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(5)
		}
		return
	}
	os.Exit(m.Run())
}
