package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if variant := os.Getenv("TEAMUP_TEST_APP_VERSION"); variant != "" {
		working, err := os.Getwd()
		if err != nil || working != os.Getenv("TEAMUP_TEST_APP_VERSION_DIR") || len(os.Args) != 2 || os.Args[1] != "--version" {
			os.Exit(3)
		}
		switch variant {
		case "first trimmed line":
			fmt.Print("  App Version 1.2.3  \nignored\n")
		case "empty first line":
			fmt.Print(" \nignored\n")
		case "nonzero exit":
			fmt.Println("1.2.3")
			os.Exit(7)
		case "byte bound":
			fmt.Print(strings.Repeat("a", 127) + "éextra")
		case "deadline":
			time.Sleep(30 * time.Second)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestReadAppVersion(t *testing.T) {
	for _, tc := range []struct {
		name, want string
	}{
		{"first trimmed line", "App Version 1.2.3"},
		{"empty first line", ""},
		{"nonzero exit", ""},
		{"byte bound", strings.Repeat("a", 127)},
		{"deadline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEAMUP_TEST_APP_VERSION", tc.name)
			t.Setenv("TEAMUP_TEST_APP_VERSION_DIR", project)
			ctx := context.Background()
			if tc.name == "deadline" {
				bounded, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
				ctx = bounded
			}
			if got := ReadAppVersion(ctx, os.Args[0], project); got != tc.want {
				t.Fatalf("version=%q, want %q", got, tc.want)
			}
		})
	}
}
