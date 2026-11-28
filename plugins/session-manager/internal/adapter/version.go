package adapter

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

const appVersionLimit = 128

// ReadAppVersion preserves the tool's display version without interpreting it.
func ReadAppVersion(ctx context.Context, binary, project string) string {
	// A version probe has a separate five-second budget from Start itself.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--version")
	cmd.Dir = project
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return ""
	}
	line, _, _ := bytes.Cut(out, []byte{'\n'})
	version := strings.TrimSpace(strings.ToValidUTF8(string(line), "�"))
	if len(version) <= appVersionLimit {
		return version
	}
	end := appVersionLimit
	for !utf8.RuneStart(version[end]) {
		end--
	}
	return version[:end]
}
