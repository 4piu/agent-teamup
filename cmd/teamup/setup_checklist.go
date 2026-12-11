package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

type setupChoice struct {
	label    string
	selected bool
}

var errSetupCancelled = errors.New("setup cancelled")

func runSetupChecklist(stdin, stdout *os.File, input *bufio.Reader, rows []setupChoice) (err error) {
	state, err := term.MakeRaw(stdin.Fd())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, term.Restore(stdin.Fd(), state)) }()
	restoreOutput, err := setupChecklistOutput(stdout)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restoreOutput()) }()

	width, _, _ := term.GetSize(stdout.Fd())
	return readSetupChecklist(input, stdout, width, rows)
}

func readSetupChecklist(input *bufio.Reader, out io.Writer, width int, rows []setupChoice) (err error) {
	cursor := 0
	lines := 0
	clear := func() error {
		if lines == 0 {
			return nil
		}
		if lines > 1 {
			if _, err := fmt.Fprintf(out, "\x1b[%dA", lines-1); err != nil {
				return err
			}
		}
		_, err := io.WriteString(out, "\r\x1b[J")
		return err
	}
	defer func() { err = errors.Join(err, clear()) }()

	for {
		var frame strings.Builder
		frame.WriteString("Choose what to set up:\n")
		for index, row := range rows {
			pointer := "  "
			if index == cursor {
				pointer = "> "
			}
			tick := ' '
			if row.selected {
				tick = 'x'
			}
			fmt.Fprintf(&frame, "%s[%c] %s\n", pointer, tick, row.label)
		}
		frame.WriteString("↑↓ move · Space select · Enter confirm")
		rendered := frame.String()
		if width > 1 {
			rendered = ansi.Hardwrap(rendered, width-1, true)
		}
		lines = strings.Count(rendered, "\n") + 1
		if _, err := io.WriteString(out, strings.ReplaceAll(rendered, "\n", "\r\n")); err != nil {
			return err
		}
		for {
			key, err := readSetupKey(input)
			if errors.Is(err, io.EOF) {
				return errSetupCancelled
			}
			if err != nil {
				return err
			}
			switch key {
			case 'k':
				cursor = (cursor + len(rows) - 1) % len(rows)
			case 'j':
				cursor = (cursor + 1) % len(rows)
			case ' ':
				rows[cursor].selected = !rows[cursor].selected
			case '\r', '\n':
				return nil
			case 3, 4:
				return errSetupCancelled
			default:
				continue
			}
			break
		}
		if err := clear(); err != nil {
			return err
		}
		lines = 0
	}
}

func readSetupKey(input *bufio.Reader) (byte, error) {
	key, err := input.ReadByte()
	if err != nil || key != '\x1b' {
		return key, err
	}
	prefix, err := input.ReadByte()
	if err != nil || (prefix != '[' && prefix != 'O') {
		return prefix, err
	}
	for {
		key, err = input.ReadByte()
		switch {
		case err != nil || key < ' ':
			return key, err
		case key == 'A':
			return 'k', nil
		case key == 'B':
			return 'j', nil
		case key >= '@':
			return 0, nil
		}
	}
}
