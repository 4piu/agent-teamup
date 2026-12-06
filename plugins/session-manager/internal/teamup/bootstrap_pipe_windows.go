package teamup

import (
	"fmt"
	"os"

	"github.com/4piu/agent-teamup/internal/parentexit"
)

func openBootstrapPipe(value string) (*os.File, error) {
	file, err := parentexit.ReadInherited(value, "teamup-bootstrap")
	if err != nil {
		return nil, fmt.Errorf("%s is missing or invalid", BootstrapFDEnv)
	}
	return file, nil
}
