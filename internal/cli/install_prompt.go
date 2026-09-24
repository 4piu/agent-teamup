package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
)

func interactiveInput(reader io.Reader) bool {
	file, ok := reader.(*os.File)
	if !ok {
		return false
	}
	descriptor := file.Fd()
	return isatty.IsTerminal(descriptor) || isatty.IsCygwinTerminal(descriptor)
}

func promptClaudeCompatibility(input io.Reader, output io.Writer) (*bool, error) {
	_, _ = io.WriteString(output, `Optional Claude delivery method:
  keep     Preserve the current choice (disabled for a new installation).
  enable   Allow idle-only terminal submission for Claude sessions in tmux.
  disable  Remove that compatibility method.
Choice [keep]: `)
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "", "keep", "k":
		return nil, nil
	case "enable", "enabled", "e", "yes", "y", "on":
		value := true
		return &value, nil
	case "disable", "disabled", "d", "no", "n", "off":
		value := false
		return &value, nil
	default:
		return nil, fmt.Errorf("unknown choice %q (expected keep, enable, or disable)", strings.TrimSpace(line))
	}
}
