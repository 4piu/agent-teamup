// Package parentexit passes a parent lifetime notification to owned children.
package parentexit

import "os"

// Pipe holds the parent's copy of the child read end and the lifetime writer.
type Pipe struct {
	reader *os.File
	writer *os.File
}

// Started closes the parent's copy of the read end after a successful exec.
func (pipe *Pipe) Started() {
	if pipe != nil {
		_ = pipe.reader.Close()
	}
}

// Close releases the pipe after a failed launch or after the child exits.
func (pipe *Pipe) Close() {
	if pipe != nil {
		_ = pipe.reader.Close()
		_ = pipe.writer.Close()
	}
}
