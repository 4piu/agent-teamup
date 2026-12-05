package main

import "os"

// parentExitPipe keeps an owned child tied to the fixture's lifetime on hosts
// without an operating-system parent-death signal.
type parentExitPipe struct {
	reader *os.File
	writer *os.File
}

func (pipe *parentExitPipe) started() {
	if pipe != nil && pipe.reader != nil {
		_ = pipe.reader.Close()
		pipe.reader = nil
	}
}

func (pipe *parentExitPipe) close() {
	if pipe == nil {
		return
	}
	if pipe.reader != nil {
		_ = pipe.reader.Close()
		pipe.reader = nil
	}
	if pipe.writer != nil {
		_ = pipe.writer.Close()
		pipe.writer = nil
	}
}
