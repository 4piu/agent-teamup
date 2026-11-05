//go:build !unix

package tuibackground

import (
	"os"
	"time"
)

func queryBackgroundDark(_, _ *os.File, _ time.Duration) (dark, ok bool) { return false, false }
