package codexproxy

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	evidenceVersion = 1
	maximumEvidence = 4 << 10
)

var (
	bindingIDPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	threadIDPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// AttachEvidence is emitted only after the proxied connector proves a
// successful attachment for the native thread armed by the manager. BindingID
// is correlation metadata and conveys no authority.
type AttachEvidence struct {
	Version       int    `json:"version"`
	BindingID     string `json:"binding_id"`
	ThreadID      string `json:"thread_id"`
	MemberID      string `json:"member_id"`
	NativeSubject string `json:"native_subject"`
}

// EvidenceListener receives one binding-scoped evidence record over a private
// Unix socket. The caller owns the containing runtime directory.
type EvidenceListener struct {
	listener  *net.UnixListener
	path      string
	bindingID string
	mu        sync.Mutex
	threadID  string
}

// ListenEvidence creates a randomly named socket inside an existing private
// runtime directory. The directory must be owned by this uid and inaccessible
// to group and other users.
func ListenEvidence(runtimeDirectory, bindingID string) (*EvidenceListener, error) {
	if !bindingIDPattern.MatchString(bindingID) {
		return nil, errors.New("invalid binding correlation")
	}
	if err := validatePrivateDirectory(runtimeDirectory); err != nil {
		return nil, err
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, errors.New("generate evidence socket name")
	}
	path := filepath.Join(runtimeDirectory, "evidence-"+hex.EncodeToString(entropy[:])+".sock")
	if len(path) > 100 {
		return nil, errors.New("evidence socket path is too long")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("listen on evidence socket")
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, errors.New("protect evidence socket")
	}
	return &EvidenceListener{listener: listener, path: path, bindingID: bindingID}, nil
}

func (listener *EvidenceListener) Path() string { return listener.path }

func (listener *EvidenceListener) Close() error { return listener.listener.Close() }

// Arm establishes the exact native identity after thread/start has returned
// and the manager has durably recorded it. It is idempotent only for the same
// canonical thread UUID.
func (listener *EvidenceListener) Arm(threadID string) error {
	if !threadIDPattern.MatchString(threadID) {
		return errors.New("invalid native thread identity")
	}
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if listener.threadID != "" && listener.threadID != threadID {
		return errors.New("evidence listener is already armed")
	}
	listener.threadID = threadID
	return nil
}

// Accept waits for one evidence record. Invalid or mismatched evidence is
// rejected rather than converted into attachment success.
func (listener *EvidenceListener) Accept(ctx context.Context) (AttachEvidence, error) {
	for {
		if err := ctx.Err(); err != nil {
			return AttachEvidence{}, err
		}
		deadline := time.Now().Add(200 * time.Millisecond)
		if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
			deadline = value
		}
		if err := listener.listener.SetDeadline(deadline); err != nil {
			return AttachEvidence{}, errors.New("set evidence accept deadline")
		}
		connection, err := listener.listener.AcceptUnix()
		if err != nil {
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				continue
			}
			return AttachEvidence{}, errors.New("accept evidence connection")
		}
		return listener.read(ctx, connection)
	}
}

func (listener *EvidenceListener) read(ctx context.Context, connection *net.UnixConn) (AttachEvidence, error) {
	defer connection.Close()
	if err := validatePeerUID(connection); err != nil {
		return AttachEvidence{}, err
	}
	deadline := time.Now().Add(2 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err := connection.SetDeadline(deadline); err != nil {
		return AttachEvidence{}, errors.New("set evidence deadline")
	}
	reader := bufio.NewReaderSize(connection, maximumEvidence+1)
	var hello evidenceHello
	if err := readEvidenceLine(reader, &hello); err != nil || hello.Version != evidenceVersion || hello.BindingID != listener.bindingID {
		return AttachEvidence{}, errors.New("invalid evidence hello")
	}
	listener.mu.Lock()
	expectedThreadID := listener.threadID
	listener.mu.Unlock()
	if expectedThreadID == "" {
		return AttachEvidence{}, errors.New("evidence listener is not armed")
	}
	if err := writeEvidenceLine(connection, evidenceChallenge{Version: evidenceVersion, ExpectedThreadID: expectedThreadID}); err != nil {
		return AttachEvidence{}, err
	}
	var evidence AttachEvidence
	if err := readEvidenceLine(reader, &evidence); err != nil {
		return AttachEvidence{}, err
	}
	if evidence.Version != evidenceVersion || evidence.BindingID != listener.bindingID ||
		evidence.ThreadID != expectedThreadID || evidence.NativeSubject != expectedThreadID ||
		!validMemberID(evidence.MemberID) {
		return AttachEvidence{}, errors.New("evidence identity mismatch")
	}
	return evidence, nil
}

func sendEvidence(ctx context.Context, socketPath string, evidence AttachEvidence) (bool, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath {
		return false, errors.New("evidence socket path must be canonical and absolute")
	}
	if err := validatePrivateDirectory(filepath.Dir(socketPath)); err != nil {
		return false, err
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	connection, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return false, errors.New("connect to evidence socket")
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return false, errors.New("evidence connection is not Unix")
	}
	defer unixConnection.Close()
	if err := validatePeerUID(unixConnection); err != nil {
		return false, err
	}
	deadline := time.Now().Add(2 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	if err := unixConnection.SetDeadline(deadline); err != nil {
		return false, errors.New("set evidence deadline")
	}
	if err := writeEvidenceLine(unixConnection, evidenceHello{Version: evidenceVersion, BindingID: evidence.BindingID}); err != nil {
		return false, err
	}
	reader := bufio.NewReaderSize(unixConnection, maximumEvidence+1)
	var challenge evidenceChallenge
	if err := readEvidenceLine(reader, &challenge); err != nil || challenge.Version != evidenceVersion || !threadIDPattern.MatchString(challenge.ExpectedThreadID) {
		return false, errors.New("invalid evidence challenge")
	}
	if evidence.NativeSubject != challenge.ExpectedThreadID {
		return false, nil
	}
	evidence.ThreadID = challenge.ExpectedThreadID
	if err := writeEvidenceLine(unixConnection, evidence); err != nil {
		return false, err
	}
	return true, nil
}

type evidenceHello struct {
	Version   int    `json:"version"`
	BindingID string `json:"binding_id"`
}

type evidenceChallenge struct {
	Version          int    `json:"version"`
	ExpectedThreadID string `json:"expected_thread_id"`
}

func readEvidenceLine(reader *bufio.Reader, target any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) == 0 || len(line) > maximumEvidence {
		return errors.New("read bounded evidence")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("decode evidence")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode evidence trailing data")
	}
	return nil
}

func writeEvidenceLine(writer io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil || len(data)+1 > maximumEvidence {
		return errors.New("encode bounded evidence")
	}
	payload := append(data, '\n')
	for len(payload) > 0 {
		written, err := writer.Write(payload)
		if err != nil {
			return errors.New("write evidence")
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		payload = payload[written:]
	}
	return nil
}

func validatePrivateDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("evidence runtime directory must be canonical and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("evidence runtime directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("evidence runtime directory has the wrong owner")
	}
	return nil
}

func validMemberID(value string) bool {
	if len(value) != 30 || !strings.HasPrefix(value, "mem_") {
		return false
	}
	const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	for _, character := range value[4:] {
		if !strings.ContainsRune(alphabet, character) {
			return false
		}
	}
	return strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}
