package configprovider

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Size caps are documented internal bounds, not user settings.
const (
	maxSettingsBytes    = 16 << 10
	MaxJSONSectionBytes = 256 << 10
	maxInstructionBytes = 64 << 10
)

const (
	settingsFile  = "settings.json"
	templatesFile = "templates.json"
	roomInstrFile = "instructions/room.md"
)

type ProblemKind uint8

const (
	// FileProblem includes I/O and whole-file parse failures. Its zero value
	// makes a new settings failure refuse unless it is explicitly per-key.
	FileProblem ProblemKind = iota
	KeyProblem
)

// Problem is one refused value or file, reported as `<file>: <key>: <reason>`.
// Kind distinguishes settings parse failures from decoded per-key problems.
type Problem struct {
	File, Key, Reason string
	Kind              ProblemKind
}

func (p Problem) String() string {
	if p.Key == "" {
		return fmt.Sprintf("%s: %s", p.File, p.Reason)
	}
	return fmt.Sprintf("%s: %s: %s", p.File, p.Key, p.Reason)
}

func fileLimit(name string) int {
	switch {
	case name == settingsFile:
		return maxSettingsBytes
	case strings.HasSuffix(name, ".md"):
		return maxInstructionBytes
	default:
		return MaxJSONSectionBytes
	}
}

// readChecked reads one file with today's checks: no symlink, a regular file
// owned by the effective user with no group or other permission bits, and
// within its size cap. A missing file returns (nil, false, nil).
func readChecked(root, name string) ([]byte, bool, error) {
	full := filepath.Join(root, filepath.FromSlash(name))
	fd, err := syscall.Open(full, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ENOENT) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("cannot be opened: %v", unwrapErrno(err))
	}
	file := os.NewFile(uintptr(fd), full)
	defer file.Close()
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return nil, false, err
	}
	limit := fileLimit(name)
	switch {
	case stat.Mode&syscall.S_IFMT != syscall.S_IFREG:
		return nil, false, errors.New("is not a regular file")
	case stat.Uid != uint32(os.Geteuid()):
		return nil, false, errors.New("is not owned by the user running the room")
	case stat.Mode&0o077 != 0:
		return nil, false, errors.New("must not be readable or writable by group or others (use mode 0600)")
	case stat.Size > int64(limit):
		return nil, false, fmt.Errorf("is larger than %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, false, fmt.Errorf("cannot be read: %v", err)
	}
	return data, true, nil
}

func unwrapErrno(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// listFiles returns the relative names of every file the folder may hold,
// in name order. Unknown files are ignored; only known locations are read.
func listFiles(root string) ([]string, error) {
	names := []string{}
	add := func(name string) { names = append(names, name) }
	for _, fixed := range []string{settingsFile, templatesFile, roomInstrFile} {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(fixed))); err == nil {
			add(fixed)
		}
	}
	for _, group := range []struct{ dir, suffix string }{{"plugins", ".json"}, {"members", ".json"}, {"instructions/channels", ".md"}} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(group.dir)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), group.suffix) && !strings.HasPrefix(entry.Name(), ".") {
				add(group.dir + "/" + entry.Name())
			}
		}
	}
	sort.Strings(names)
	return names, nil
}

// objectFields decodes a JSON object, refusing duplicates, trailing data and
// anything that is not an object. Fields keep their raw values.
func objectFields(data []byte) (map[string]json.RawMessage, []string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	opening, err := decoder.Token()
	if err != nil {
		return nil, nil, fmt.Errorf("is not valid JSON: %v", err)
	}
	if delim, ok := opening.(json.Delim); !ok || delim != '{' {
		return nil, nil, errors.New("must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	var order []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, nil, fmt.Errorf("is not valid JSON: %v", err)
		}
		name := token.(string)
		if _, dup := fields[name]; dup {
			return nil, nil, fmt.Errorf("%s: appears twice", name)
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, nil, fmt.Errorf("is not valid JSON: %v", err)
		}
		fields[name] = raw
		order = append(order, name)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, nil, fmt.Errorf("is not valid JSON: %v", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, nil, errors.New("has data after the closing brace")
	}
	return fields, order, nil
}

// CheckPluginFile is the format check a plugin's file in the configuration
// folder must pass: at most MaxJSONSectionBytes of one JSON object without
// repeated names. The provider applies it at load; the installer applies it to
// a bundle's default file before writing it.
func CheckPluginFile(data []byte) error {
	if len(data) > MaxJSONSectionBytes {
		return fmt.Errorf("is larger than the limit of at most %d bytes", MaxJSONSectionBytes)
	}
	_, _, err := objectFields(data)
	return err
}

// Revision is the first 12 hex characters of a SHA-256 over every file's
// relative name and content, in name order.
func Revision(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	sum := sha256.New()
	for _, name := range names {
		fmt.Fprintf(sum, "%d:%s:%d:", len(name), name, len(files[name]))
		sum.Write(files[name])
	}
	return hex.EncodeToString(sum.Sum(nil))[:12]
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkInstruction applies the instruction text rules. Empty means cleared;
// text with only whitespace is invalid.
func checkInstruction(data []byte) string {
	if !utf8.Valid(data) {
		return "is not valid UTF-8"
	}
	if len(data) > 0 && len(bytes.TrimSpace(data)) == 0 {
		return "has only whitespace; delete the file to clear it"
	}
	return ""
}

// SectionOf names the section a file belongs to.
func SectionOf(name string) string {
	switch {
	case name == settingsFile:
		return "settings"
	case name == templatesFile:
		return "templates"
	case strings.HasPrefix(name, "plugins/"):
		return "plugins/" + strings.TrimSuffix(path.Base(name), ".json")
	case strings.HasPrefix(name, "members/"):
		return "members"
	default:
		return "instructions"
	}
}
