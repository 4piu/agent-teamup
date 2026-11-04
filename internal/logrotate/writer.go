// Package logrotate implements the shared, line-preserving on-disk log protocol.
package logrotate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

type Policy struct {
	MaxBytes int64
	Keep     int
}

func DefaultPolicy() Policy { return Policy{10 << 20, 3} }

// Writer owns one append descriptor. Policy and Enabled must be safe to call
// during Write; they must not call back into this writer.
type Writer struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	pending  []byte
	policy   func() Policy
	enabled  func() bool
	warnings io.Writer
	stderr   bool
	outage   *fileOutage
	closed   bool
}

// Failure state follows the file within this process, including a plugin's
// replacement writer. Successful unreferenced state is released immediately;
// an outstanding outage remains until a later write to the file succeeds.
type fileOutage struct {
	mu     sync.Mutex
	failed bool
	refs   int // guarded by fileOutages
}

var fileOutages = struct {
	sync.Mutex
	byPath map[string]*fileOutage
}{byPath: make(map[string]*fileOutage)}

func New(path string, policy func() Policy, warnings io.Writer) *Writer {
	path = filepath.Clean(path)
	fileOutages.Lock()
	state := fileOutages.byPath[path]
	if state == nil {
		state = &fileOutage{}
		fileOutages.byPath[path] = state
	}
	state.refs++
	fileOutages.Unlock()
	return &Writer{path: path, policy: policy, warnings: warnings, outage: state}
}
func (w *Writer) SetEnabled(f func() bool) { w.mu.Lock(); defer w.mu.Unlock(); w.enabled = f }
func (w *Writer) RedirectStderr()          { w.mu.Lock(); defer w.mu.Unlock(); w.stderr = true }
func (w *Writer) limits() Policy {
	p := DefaultPolicy()
	if w.policy != nil {
		p = w.policy()
	}
	if p.MaxBytes <= 0 || p.Keep < 1 {
		return DefaultPolicy()
	}
	return p
}
func (w *Writer) writeLine(line []byte, policy Policy) {
	w.outage.mu.Lock()
	defer w.outage.mu.Unlock()
	err := w.line(line, policy)
	if err != nil && !w.outage.failed && w.warnings != nil {
		fmt.Fprintf(w.warnings, "Couldn't write %s: %v.\n", w.path, err)
	}
	w.outage.failed = err != nil
}

func (w *Writer) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.enabled != nil && !w.enabled() {
		w.pending = nil
		return len(data), nil
	}
	w.pending = append(w.pending, data...)
	for len(w.pending) > 0 {
		p := w.limits()
		n := bytes.IndexByte(w.pending, '\n') + 1
		if n == 0 {
			if int64(len(w.pending)) < p.MaxBytes {
				break
			}
			n = int(p.MaxBytes)
		}
		line := w.pending[:n]
		w.writeLine(line, p)
		w.pending = w.pending[n:]
	}
	return len(data), nil // Logging failure must never stop a plugin's stderr drain.
}
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if len(w.pending) > 0 && (w.enabled == nil || w.enabled()) {
		w.writeLine(w.pending, w.limits())
	}
	w.pending = nil
	w.outage.mu.Lock()
	fileOutages.Lock()
	w.outage.refs--
	if w.outage.refs == 0 && !w.outage.failed {
		delete(fileOutages.byPath, w.path)
	}
	fileOutages.Unlock()
	w.outage.mu.Unlock()
	if w.file != nil {
		return w.file.Close()
	}
	return nil
}
func (w *Writer) open() error {
	// Inspect existing ancestors before mkdir so a symlink cannot redirect even
	// directory creation outside the log tree.
	for dir := filepath.Dir(w.path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe log directory %s", dir)
		}
	}
	if err := os.MkdirAll(filepath.Dir(w.path), 0700); err != nil {
		return err
	}
	// Refuse symlinks and non-private paths instead of following them.
	for dir := filepath.Dir(w.path); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() || !private(info) {
			return fmt.Errorf("unsafe log directory %s", dir)
		}
		if dir == filepath.Dir(filepath.Dir(w.path)) {
			break
		}
	}
	f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !private(info) {
		f.Close()
		return errors.Join(err, errors.New("log must be a private regular file"))
	}
	w.file = f
	return nil
}
func (w *Writer) locked() error {
	for {
		if w.file == nil {
			if err := w.open(); err != nil {
				return err
			}
		}
		if err := syscall.Flock(int(w.file.Fd()), syscall.LOCK_EX); err != nil {
			return err
		}
		opened, err := w.file.Stat()
		if err != nil {
			syscall.Flock(int(w.file.Fd()), syscall.LOCK_UN)
			return err
		}
		current, err := os.Lstat(w.path)
		if err == nil && os.SameFile(opened, current) {
			if w.stderr {
				if err := syscall.Dup2(int(w.file.Fd()), 2); err != nil {
					syscall.Flock(int(w.file.Fd()), syscall.LOCK_UN)
					return err
				}
			}
			return nil
		}
		syscall.Flock(int(w.file.Fd()), syscall.LOCK_UN)
		w.file.Close()
		w.file = nil
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
}
func (w *Writer) rotate(p Policy) error {
	entries, err := os.ReadDir(filepath.Dir(w.path))
	if err != nil {
		return err
	}
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), filepath.Base(w.path)+".")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(suffix)
		if err == nil && n >= p.Keep {
			if err := os.Remove(filepath.Join(filepath.Dir(w.path), e.Name())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	for n := p.Keep - 1; n >= 1; n-- {
		if err := os.Rename(w.path+"."+strconv.Itoa(n), w.path+"."+strconv.Itoa(n+1)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil {
		return err
	}
	old := w.file
	w.file = nil
	// Keep the old inode locked until the new current inode is locked.
	if err := w.locked(); err != nil {
		w.file = old
		return err
	}
	syscall.Flock(int(old.Fd()), syscall.LOCK_UN)
	old.Close()
	return nil
}
func (w *Writer) line(line []byte, p Policy) error {
	if err := w.locked(); err != nil {
		return err
	}
	defer func() {
		if w.file != nil {
			syscall.Flock(int(w.file.Fd()), syscall.LOCK_UN)
		}
	}()
	if w.enabled != nil && !w.enabled() {
		if err := os.Remove(w.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	info, err := w.file.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 && info.Size()+int64(len(line)) > p.MaxBytes {
		if err := w.rotate(p); err != nil {
			return err
		}
	}
	n, err := w.file.Write(line)
	if err != nil {
		return err
	}
	if n != len(line) {
		return io.ErrShortWrite
	}
	if int64(len(line)) > p.MaxBytes {
		return w.rotate(p)
	}
	return nil
}

// IsRotation recognizes positive numeric rotation suffixes only.
func IsRotation(name string) (string, bool) {
	base, suffix, ok := strings.Cut(name, ".log.")
	if !ok {
		return name, false
	}
	n, err := strconv.Atoi(suffix)
	return base + ".log", err == nil && n > 0
}

func private(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0077 == 0 && info.Mode()&os.ModeSymlink == 0
}
