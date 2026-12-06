package toolchain

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeVersionFixture(t *testing.T, binary string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "main.go")
	const fixture = "package main\nimport \"fmt\";func main(){fmt.Println(`{\"name\":\"teamup\",\"version\":\"1.2.3\",\"commit\":\"abc\",\"build_time\":\"now\"}`)}"
	if err := os.WriteFile(src, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("go", "build", "-o", binary, src).CombinedOutput(); err != nil {
		t.Fatalf("build version fixture: %v: %s", err, output)
	}
}
