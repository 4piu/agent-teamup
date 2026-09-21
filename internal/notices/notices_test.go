package notices

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGeneratedThirdPartyNoticesAreCurrent(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test source")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(source), "..", ".."))
	generated := filepath.Join(t.TempDir(), "THIRD_PARTY_NOTICES.txt")
	command := exec.Command(filepath.Join(repository, "scripts", "generate-base-notices.sh"), generated)
	command.Dir = repository
	command.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate notice inventory: %v\n%s", err, output)
	}
	want, err := os.ReadFile(generated)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal([]byte(thirdParty), want) {
		t.Fatal("embedded third-party notices are stale; run scripts/generate-base-notices.sh internal/notices/THIRD_PARTY_NOTICES.txt")
	}
	for _, required := range []string{
		"Component: Go standard library and runtime",
		"Component: github.com/modelcontextprotocol/go-sdk",
		"Component: modernc.org/libc",
		"License file: LICENSE-3RD-PARTY.md",
	} {
		if !strings.Contains(thirdParty, required) {
			t.Errorf("notice inventory omitted %q", required)
		}
	}
}
