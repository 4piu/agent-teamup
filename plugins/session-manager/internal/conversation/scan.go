package conversation

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
)

const boundaryBudget = 64 << 20
const blockSize = 32 << 10

// diskScan caches one block. Directional scans never reread a block; metrics
// count real ReadAt bytes, including bounded lookahead.
type diskScan struct {
	f     *os.File
	size  int64
	base  int64
	block []byte
	read  int64
	kept  int64
	ctx   context.Context
}

func (s *diskScan) chunk(offset int64) ([]byte, int64, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, 0, err
	}
	if offset < 0 || offset >= s.size {
		return nil, 0, io.EOF
	}
	if s.block != nil && offset >= s.base && offset < s.base+int64(len(s.block)) {
		return s.block, s.base, nil
	}
	base := offset / blockSize * blockSize
	n := min(int64(blockSize), s.size-base)
	buf := make([]byte, n)
	got, err := s.f.ReadAt(buf, base)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	s.read += int64(got)
	if int64(got) != n {
		return nil, 0, io.ErrUnexpectedEOF
	}
	s.base, s.block = base, buf
	return s.block, base, nil
}

func (s *diskScan) atLineStart(offset, end int64) (bool, error) {
	if offset > end {
		return false, nil
	}
	if offset == 0 || offset == end {
		return true, nil
	}
	block, base, err := s.chunk(offset - 1)
	if err != nil {
		return false, err
	}
	return block[offset-1-base] == '\n', nil
}

// completeEnd excludes the file's unfinished final record.
func (s *diskScan) completeEnd() (int64, error) {
	pos := s.size
	for pos > 0 {
		block, base, err := s.chunk(pos - 1)
		if err != nil {
			return 0, err
		}
		hi := int(pos - base)
		if i := bytes.LastIndexByte(block[:hi], '\n'); i >= 0 {
			return base + int64(i) + 1, nil
		}
		pos = base
		if s.read >= boundaryBudget-blockSize {
			return 0, errors.New("unfinished history line exceeds boundary scan budget")
		}
	}
	return 0, nil
}

type diskLine struct {
	start, end   int64
	data         []byte
	large        bool
	continuation *position
}

func (s *diskScan) previous(end int64) (diskLine, error) {
	line := diskLine{end: end}
	pos := end - 1
	// The terminating newline is excluded. Fragments are kept in reverse
	// chunk order, discarded immediately when the line exceeds 8 MiB.
	var parts [][]byte
	kept := 0
	for pos > 0 {
		block, base, err := s.chunk(pos - 1)
		if err != nil {
			return line, err
		}
		hi := int(pos - base)
		lo := 0
		i := bytes.LastIndexByte(block[:hi], '\n')
		if i >= 0 {
			lo = i + 1
		}
		part := block[lo:hi]
		kept += len(part)
		if kept <= scanBudget && !line.large {
			parts = append(parts, append([]byte(nil), part...))
		} else {
			line.large = true
			parts = nil
		}
		pos = base + int64(lo)
		if i >= 0 || pos == 0 {
			line.start = pos
			break
		}
		if s.read >= boundaryBudget-blockSize {
			line.continuation = &position{Offset: pos, Origin: end, Scan: "b"}
			return line, nil
		}
	}
	if !line.large {
		line.data = make([]byte, 0, kept)
		for i := len(parts) - 1; i >= 0; i-- {
			line.data = append(line.data, parts[i]...)
		}
	}
	return line, nil
}
func (s *diskScan) next(start, end int64) (diskLine, error) {
	line := diskLine{start: start}
	pos := start
	var out []byte
	for pos < end {
		block, base, err := s.chunk(pos)
		if err != nil {
			return line, err
		}
		lo := int(pos - base)
		hi := min(len(block), int(end-base))
		part := block[lo:hi]
		i := bytes.IndexByte(part, '\n')
		if i >= 0 {
			part = part[:i]
		}
		if !line.large {
			if len(out)+len(part) <= scanBudget {
				out = append(out, part...)
			} else {
				line.large = true
				out = nil
			}
		}
		pos += int64(len(part))
		if i >= 0 {
			line.end = pos + 1
			line.data = out
			return line, nil
		}
		if s.read >= boundaryBudget-blockSize {
			line.end = pos
			line.continuation = &position{Offset: pos, Origin: start, Scan: "a"}
			return line, nil
		}
	}
	return line, io.EOF
}

// resume carries no raw contents between reads, only the two scan positions.
func (s *diskScan) resume(state position, end int64) (diskLine, error) {
	pos := state.Offset
	if state.Scan == "b" {
		line := diskLine{end: state.Origin, large: true}
		for pos > 0 {
			block, base, err := s.chunk(pos - 1)
			if err != nil {
				return line, err
			}
			hi := int(pos - base)
			if i := bytes.LastIndexByte(block[:hi], '\n'); i >= 0 {
				line.start = base + int64(i) + 1
				return line, nil
			}
			pos = base
			if pos == 0 {
				return line, nil
			}
			if s.read >= boundaryBudget-blockSize {
				line.continuation = &position{Conversation: state.Conversation, Offset: pos, Origin: state.Origin, Scan: "b"}
				return line, nil
			}
		}
		return line, nil
	}
	line := diskLine{start: state.Origin, large: true}
	for pos < end {
		block, base, err := s.chunk(pos)
		if err != nil {
			return line, err
		}
		lo := int(pos - base)
		hi := min(len(block), int(end-base))
		part := block[lo:hi]
		if i := bytes.IndexByte(part, '\n'); i >= 0 {
			line.end = pos + int64(i) + 1
			return line, nil
		}
		pos += int64(len(part))
		if s.read >= boundaryBudget-blockSize {
			line.end = pos
			line.continuation = &position{Conversation: state.Conversation, Offset: pos, Origin: state.Origin, Scan: "a"}
			return line, nil
		}
	}
	return line, io.EOF
}
