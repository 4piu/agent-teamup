package cli

import (
	"fmt"
	"io"

	"github.com/4piu/agent-teamup/internal/notices"
)

func runLicenses(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		return usageError(stderr, "usage: teamup licenses")
	}
	if err := notices.WriteThirdParty(stdout); err != nil {
		_, _ = fmt.Fprintln(stderr, "teamup: write third-party notices: output failed")
		return ExitFailure
	}
	return ExitOK
}
