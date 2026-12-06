package adapter

import (
	"bytes"
	"context"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func versionOutput(ctx context.Context, binary, project string) ([]byte, error) {
	cmd := nativeprocess.NewGroupProbe(ctx, binary, "--version")
	cmd.Dir = project
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	err := cmd.Wait()
	return out.Bytes(), err
}
