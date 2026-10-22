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
	lifecycleVersion = 1
	maximumEvidence  = 4 << 10
	controlTimeout   = 2 * time.Second
)

var (
	bindingIDPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	threadIDPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// AttachEvidence is accepted only after the proxied connector proves a
// successful attachment for the native thread armed by the manager. BindingID
// is correlation metadata and conveys no authority.
type AttachEvidence struct {
	Version       int    `json:"version"`
	BindingID     string `json:"binding_id"`
	ThreadID      string `json:"thread_id"`
	MemberID      string `json:"member_id"`
	NativeSubject string `json:"native_subject"`
}

// DrainResult proves either that the active proxy child acknowledged its
// exit, or that the delivery fence was installed while no active peer
// existed. Graceful is true only when an active peer acknowledged graceful
// exit; Outcome distinguishes no-peer and non-graceful cases.
type DrainResult struct {
	Graceful bool
	Outcome  string
}

const (
	DrainOutcomeGraceful    = "drained_graceful"
	DrainOutcomeNoPeer      = "drained_no_peer"
	DrainOutcomeNonGraceful = "active_peer_non_graceful"
)

// EvidenceListener owns one private, binding-scoped lifecycle endpoint. It
// retains the historical name while attachment evidence and drain control now
// share one persistent authenticated connection.
type EvidenceListener struct {
	listener  *net.UnixListener
	path      string
	bindingID string

	mu       sync.Mutex
	closed   bool
	draining bool
	threadID string
	active   *managerPeer
	peers    map[*managerPeer]struct{}
	notify   chan struct{}
	evidence chan AttachEvidence
	done     chan struct{}
	closeOne sync.Once
	armMu    sync.Mutex
	// beforeReady is a deterministic handshake seam used only by package tests.
	beforeReady func()
}

// LifecycleListener is the preferred name for the persistent endpoint.
// EvidenceListener remains an alias-compatible name for manager integration
// written against the earlier one-shot seam.
type LifecycleListener = EvidenceListener

func ListenLifecycle(runtimeDirectory, bindingID string) (*LifecycleListener, error) {
	return ListenEvidence(runtimeDirectory, bindingID)
}

// ListenEvidence creates a randomly named socket inside an existing private
// runtime directory and begins accepting proxy lifecycle connections. The
// directory must be owned by this uid and inaccessible to group and others.
func ListenEvidence(runtimeDirectory, bindingID string) (*EvidenceListener, error) {
	if !bindingIDPattern.MatchString(bindingID) {
		return nil, errors.New("invalid binding correlation")
	}
	if err := validatePrivateDirectory(runtimeDirectory); err != nil {
		return nil, err
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, errors.New("generate lifecycle socket name")
	}
	path := filepath.Join(runtimeDirectory, "lifecycle-"+hex.EncodeToString(entropy[:])+".sock")
	if len(path) > 100 {
		return nil, errors.New("lifecycle socket path is too long")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("listen on lifecycle socket")
	}
	listener.SetUnlinkOnClose(true)
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, errors.New("protect lifecycle socket")
	}
	result := &EvidenceListener{
		listener: listener, path: path, bindingID: bindingID,
		peers: make(map[*managerPeer]struct{}), notify: make(chan struct{}, 1),
		evidence: make(chan AttachEvidence, 1), done: make(chan struct{}),
	}
	go result.acceptLoop()
	return result, nil
}

func (listener *EvidenceListener) Path() string { return listener.path }

// WaitConnected establishes that the request-local proxy reached the manager
// lifecycle endpoint. It does not establish a native identity or attachment.
func (listener *EvidenceListener) WaitConnected(ctx context.Context) error {
	for {
		listener.mu.Lock()
		connected, closed := listener.active != nil && listener.active.ready, listener.closed
		listener.mu.Unlock()
		if connected {
			return nil
		}
		if closed {
			return errors.New("lifecycle endpoint is closed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-listener.notify:
		case <-listener.done:
			return errors.New("lifecycle endpoint is closed")
		}
	}
}

// Arm establishes the exact native identity after thread/start or resume has
// returned and the manager has durably recorded it. It is idempotent only for
// the same canonical UUID. Arm uses a bounded internal acknowledgement wait;
// ArmContext is available to callers with a tighter operation deadline.
func (listener *EvidenceListener) Arm(threadID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
	defer cancel()
	return listener.ArmContext(ctx, threadID)
}

func (listener *EvidenceListener) ArmContext(ctx context.Context, threadID string) error {
	if !threadIDPattern.MatchString(threadID) {
		return errors.New("invalid native thread identity")
	}
	listener.armMu.Lock()
	defer listener.armMu.Unlock()
	listener.mu.Lock()
	if listener.threadID != "" && listener.threadID != threadID {
		listener.mu.Unlock()
		return errors.New("lifecycle endpoint is already armed")
	}
	if listener.draining || listener.closed {
		listener.mu.Unlock()
		return errors.New("lifecycle endpoint cannot be armed")
	}
	listener.threadID = threadID
	listener.mu.Unlock()
	if err := listener.WaitConnected(ctx); err != nil {
		return err
	}
	listener.mu.Lock()
	peer := listener.active
	listener.mu.Unlock()
	if peer == nil {
		return errors.New("proxy lifecycle connection is unavailable")
	}
	return peer.arm(ctx, threadID)
}

// Accept waits for the first exact attachment evidence carried by the active
// lifecycle session. Mismatched candidates are rejected by the proxy and are
// never delivered here.
func (listener *EvidenceListener) Accept(ctx context.Context) (AttachEvidence, error) {
	return listener.AwaitAttach(ctx)
}

func (listener *EvidenceListener) AwaitAttach(ctx context.Context) (AttachEvidence, error) {
	select {
	case evidence := <-listener.evidence:
		return evidence, nil
	case <-ctx.Done():
		return AttachEvidence{}, ctx.Err()
	case <-listener.done:
		return AttachEvidence{}, errors.New("lifecycle endpoint is closed")
	}
}

// Drain installs an in-memory fence before requesting shutdown. The fence
// remains until Close; any reconnect receives an immediate drain instruction
// before it can launch a connector child.
func (listener *EvidenceListener) Drain(ctx context.Context) (DrainResult, error) {
	for {
		listener.mu.Lock()
		if listener.closed {
			listener.mu.Unlock()
			return DrainResult{}, errors.New("lifecycle endpoint is closed")
		}
		listener.draining = true
		peer := listener.active
		if peer == nil {
			listener.mu.Unlock()
			return DrainResult{Outcome: DrainOutcomeNoPeer}, nil
		}
		if peer.ready {
			listener.mu.Unlock()
			return peer.drain(ctx)
		}
		listener.mu.Unlock()
		select {
		case <-ctx.Done():
			return DrainResult{}, ctx.Err()
		case <-listener.notify:
		case <-listener.done:
			return DrainResult{}, errors.New("lifecycle endpoint is closed")
		}
	}
}

func (listener *EvidenceListener) Close() error {
	var result error
	listener.closeOne.Do(func() {
		listener.mu.Lock()
		listener.closed = true
		peers := make([]*managerPeer, 0, len(listener.peers))
		for peer := range listener.peers {
			peers = append(peers, peer)
		}
		listener.mu.Unlock()
		result = listener.listener.Close()
		for _, peer := range peers {
			_ = peer.close()
		}
		close(listener.done)
		listener.signal()
	})
	return result
}

func (listener *EvidenceListener) acceptLoop() {
	for {
		connection, err := listener.listener.AcceptUnix()
		if err != nil {
			return
		}
		go listener.register(connection)
	}
}

func (listener *EvidenceListener) register(connection *net.UnixConn) {
	if err := validatePeerUID(connection); err != nil {
		_ = connection.Close()
		return
	}
	_ = connection.SetDeadline(time.Now().Add(controlTimeout))
	reader := bufio.NewReaderSize(connection, maximumEvidence+1)
	var hello lifecycleMessage
	if readEvidenceLine(reader, &hello) != nil || hello.Type != "hello" || hello.Version != lifecycleVersion || hello.BindingID != listener.bindingID || !hello.only("type", "version", "binding_id") {
		_ = connection.Close()
		return
	}
	listener.mu.Lock()
	if listener.closed || (!listener.draining && listener.active != nil) {
		listener.mu.Unlock()
		_ = connection.Close()
		return
	}
	draining, threadID := listener.draining, listener.threadID
	peer := newManagerPeer(connection, reader, listener)
	listener.peers[peer] = struct{}{}
	if !draining {
		listener.active = peer
	}
	listener.mu.Unlock()
	if listener.beforeReady != nil {
		listener.beforeReady()
	}
	// Linearize readiness with Drain. If the fence was installed while this
	// registration was handshaking, it receives draining readiness and can
	// never become the active delivery peer.
	listener.mu.Lock()
	draining = listener.draining
	if draining && listener.active == peer {
		listener.active = nil
	}
	err := peer.write(context.Background(), lifecycleMessage{Type: "ready", Version: lifecycleVersion, Drain: boolPointer(draining)})
	if err != nil {
		listener.mu.Unlock()
		peer.finish(err)
		return
	}
	_ = connection.SetDeadline(time.Time{})
	if draining {
		listener.mu.Unlock()
		listener.signal()
		return
	}
	peer.ready = true
	listener.mu.Unlock()
	go peer.readLoop()
	listener.signal()
	if threadID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), controlTimeout)
		_ = peer.arm(ctx, threadID)
		cancel()
	}
}

func (listener *EvidenceListener) receiveEvidence(peer *managerPeer, message lifecycleMessage) bool {
	listener.mu.Lock()
	valid := !listener.closed && peer == listener.active && listener.threadID != "" &&
		message.Version == lifecycleVersion && message.BindingID == listener.bindingID &&
		message.ThreadID == listener.threadID && message.NativeSubject == listener.threadID &&
		validMemberID(message.MemberID) && message.only("type", "version", "binding_id", "thread_id", "member_id", "native_subject")
	listener.mu.Unlock()
	if !valid {
		return false
	}
	evidence := AttachEvidence{Version: lifecycleVersion, BindingID: message.BindingID, ThreadID: message.ThreadID, MemberID: message.MemberID, NativeSubject: message.NativeSubject}
	select {
	case listener.evidence <- evidence:
	default:
	}
	return true
}

func (listener *EvidenceListener) remove(peer *managerPeer) {
	listener.mu.Lock()
	delete(listener.peers, peer)
	if listener.active == peer {
		listener.active = nil
	}
	listener.mu.Unlock()
	listener.signal()
}

func (listener *EvidenceListener) signal() {
	select {
	case listener.notify <- struct{}{}:
	default:
	}
}

type managerPeer struct {
	connection *net.UnixConn
	reader     *bufio.Reader
	listener   *EvidenceListener
	writeMu    sync.Mutex
	armMu      sync.Mutex
	drainMu    sync.Mutex
	armed      chan string
	drained    chan DrainResult
	done       chan struct{}
	mu         sync.Mutex
	err        error
	once       sync.Once
	ready      bool // guarded by listener.mu
}

func newManagerPeer(connection *net.UnixConn, reader *bufio.Reader, listener *EvidenceListener) *managerPeer {
	return &managerPeer{connection: connection, reader: reader, listener: listener, armed: make(chan string, 1), drained: make(chan DrainResult, 1), done: make(chan struct{})}
}

func (peer *managerPeer) arm(ctx context.Context, threadID string) error {
	peer.armMu.Lock()
	defer peer.armMu.Unlock()
	if err := peer.write(ctx, lifecycleMessage{Type: "arm", Version: lifecycleVersion, ThreadID: threadID}); err != nil {
		return err
	}
	select {
	case acknowledged := <-peer.armed:
		if acknowledged != threadID {
			return errors.New("proxy armed a different native identity")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-peer.done:
		return peer.terminalError()
	}
}

func (peer *managerPeer) drain(ctx context.Context) (DrainResult, error) {
	peer.drainMu.Lock()
	defer peer.drainMu.Unlock()
	if err := peer.write(ctx, lifecycleMessage{Type: "drain", Version: lifecycleVersion}); err != nil {
		return DrainResult{}, err
	}
	select {
	case result := <-peer.drained:
		return result, nil
	case <-ctx.Done():
		return DrainResult{}, ctx.Err()
	case <-peer.done:
		return DrainResult{}, peer.terminalError()
	}
}

func (peer *managerPeer) readLoop() {
	for {
		var message lifecycleMessage
		if err := readEvidenceLine(peer.reader, &message); err != nil {
			peer.finish(err)
			return
		}
		if message.Version != lifecycleVersion {
			peer.finish(errors.New("invalid lifecycle version"))
			return
		}
		switch message.Type {
		case "armed":
			if !threadIDPattern.MatchString(message.ThreadID) || !message.only("type", "version", "thread_id") {
				peer.finish(errors.New("invalid arm acknowledgement"))
				return
			}
			select {
			case peer.armed <- message.ThreadID:
			default:
				peer.finish(errors.New("unexpected arm acknowledgement"))
				return
			}
		case "attach":
			accepted := peer.listener.receiveEvidence(peer, message)
			if err := peer.write(context.Background(), lifecycleMessage{Type: "attach_ack", Version: lifecycleVersion, Accepted: boolPointer(accepted)}); err != nil {
				peer.finish(err)
				return
			}
		case "drained":
			if message.Graceful == nil || !message.only("type", "version", "graceful") {
				peer.finish(errors.New("invalid drain acknowledgement"))
				return
			}
			outcome := DrainOutcomeNonGraceful
			if *message.Graceful {
				outcome = DrainOutcomeGraceful
			}
			select {
			case peer.drained <- DrainResult{Graceful: *message.Graceful, Outcome: outcome}:
			default:
				peer.finish(errors.New("unexpected drain acknowledgement"))
				return
			}
		default:
			peer.finish(errors.New("unexpected lifecycle message"))
			return
		}
	}
}

func (peer *managerPeer) write(ctx context.Context, message lifecycleMessage) error {
	peer.writeMu.Lock()
	defer peer.writeMu.Unlock()
	if err := setConnectionDeadline(peer.connection, ctx); err != nil {
		return err
	}
	err := writeEvidenceLine(peer.connection, message)
	_ = peer.connection.SetWriteDeadline(time.Time{})
	return err
}

func (peer *managerPeer) terminalError() error {
	peer.mu.Lock()
	defer peer.mu.Unlock()
	if peer.err != nil {
		return peer.err
	}
	return errors.New("proxy lifecycle connection ended")
}

func (peer *managerPeer) finish(err error) {
	peer.once.Do(func() {
		peer.mu.Lock()
		peer.err = err
		peer.mu.Unlock()
		_ = peer.connection.Close()
		close(peer.done)
		peer.listener.remove(peer)
	})
}

func (peer *managerPeer) close() error {
	peer.finish(errors.New("lifecycle endpoint closed"))
	return nil
}

type lifecycleClient struct {
	connection *net.UnixConn
	reader     *bufio.Reader
	bindingID  string
	writeMu    sync.Mutex
	mu         sync.Mutex
	threadID   string
	attachAck  chan bool
	drain      chan struct{}
	drainOnce  sync.Once
	lost       chan error
	closeOnce  sync.Once
}

func connectLifecycle(ctx context.Context, socketPath, bindingID string) (*lifecycleClient, bool, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath {
		return nil, false, errors.New("lifecycle socket path must be canonical and absolute")
	}
	if err := validatePrivateDirectory(filepath.Dir(socketPath)); err != nil {
		return nil, false, err
	}
	dialer := net.Dialer{Timeout: controlTimeout}
	connection, err := dialer.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return nil, false, errors.New("connect to lifecycle socket")
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		_ = connection.Close()
		return nil, false, errors.New("lifecycle connection is not Unix")
	}
	if err := validatePeerUID(unixConnection); err != nil {
		_ = unixConnection.Close()
		return nil, false, err
	}
	client := &lifecycleClient{connection: unixConnection, reader: bufio.NewReaderSize(unixConnection, maximumEvidence+1), bindingID: bindingID, attachAck: make(chan bool, 1), drain: make(chan struct{}), lost: make(chan error, 1)}
	if err := unixConnection.SetDeadline(boundedDeadline(ctx)); err != nil {
		_ = unixConnection.Close()
		return nil, false, errors.New("set lifecycle handshake deadline")
	}
	if err := writeEvidenceLine(unixConnection, lifecycleMessage{Type: "hello", Version: lifecycleVersion, BindingID: bindingID}); err != nil {
		_ = unixConnection.Close()
		return nil, false, err
	}
	var ready lifecycleMessage
	if readEvidenceLine(client.reader, &ready) != nil || ready.Type != "ready" || ready.Version != lifecycleVersion || ready.Drain == nil || !ready.only("type", "version", "drain") {
		_ = unixConnection.Close()
		return nil, false, errors.New("invalid lifecycle readiness response")
	}
	_ = unixConnection.SetDeadline(time.Time{})
	if *ready.Drain {
		_ = client.write(context.Background(), lifecycleMessage{Type: "drained", Version: lifecycleVersion, Graceful: boolPointer(true)})
		_ = unixConnection.Close()
		return nil, true, nil
	}
	go client.readLoop()
	return client, false, nil
}

func (client *lifecycleClient) readLoop() {
	for {
		var message lifecycleMessage
		if err := readEvidenceLine(client.reader, &message); err != nil {
			client.fail(err)
			return
		}
		if message.Version != lifecycleVersion {
			client.fail(errors.New("invalid lifecycle version"))
			return
		}
		switch message.Type {
		case "arm":
			if !threadIDPattern.MatchString(message.ThreadID) || !message.only("type", "version", "thread_id") {
				client.fail(errors.New("invalid lifecycle arm"))
				return
			}
			client.mu.Lock()
			if client.threadID != "" && client.threadID != message.ThreadID {
				client.mu.Unlock()
				client.fail(errors.New("native lifecycle identity changed"))
				return
			}
			client.threadID = message.ThreadID
			client.mu.Unlock()
			if err := client.write(context.Background(), lifecycleMessage{Type: "armed", Version: lifecycleVersion, ThreadID: message.ThreadID}); err != nil {
				client.fail(err)
				return
			}
		case "attach_ack":
			if message.Accepted == nil || !message.only("type", "version", "accepted") {
				client.fail(errors.New("invalid attach acknowledgement"))
				return
			}
			select {
			case client.attachAck <- *message.Accepted:
			default:
				client.fail(errors.New("unexpected attach acknowledgement"))
				return
			}
		case "drain":
			if !message.only("type", "version") {
				client.fail(errors.New("invalid lifecycle drain"))
				return
			}
			client.drainOnce.Do(func() { close(client.drain) })
		default:
			client.fail(errors.New("unexpected lifecycle message"))
			return
		}
	}
}

func (client *lifecycleClient) emitEvidence(ctx context.Context, evidence AttachEvidence) (bool, error) {
	client.mu.Lock()
	threadID := client.threadID
	client.mu.Unlock()
	if threadID == "" || evidence.NativeSubject != threadID {
		return false, nil
	}
	message := lifecycleMessage{Type: "attach", Version: lifecycleVersion, BindingID: client.bindingID, ThreadID: threadID, MemberID: evidence.MemberID, NativeSubject: evidence.NativeSubject}
	if err := client.write(ctx, message); err != nil {
		return false, err
	}
	select {
	case accepted := <-client.attachAck:
		return accepted, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case err := <-client.lost:
		return false, err
	}
}

func (client *lifecycleClient) acknowledgeDrain(ctx context.Context, graceful bool) error {
	return client.write(ctx, lifecycleMessage{Type: "drained", Version: lifecycleVersion, Graceful: boolPointer(graceful)})
}

func (client *lifecycleClient) write(ctx context.Context, message lifecycleMessage) error {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	if err := setConnectionDeadline(client.connection, ctx); err != nil {
		return err
	}
	err := writeEvidenceLine(client.connection, message)
	_ = client.connection.SetWriteDeadline(time.Time{})
	return err
}

func (client *lifecycleClient) fail(err error) {
	client.closeOnce.Do(func() {
		_ = client.connection.Close()
		select {
		case client.lost <- err:
		default:
		}
	})
}

func (client *lifecycleClient) close() { client.fail(errors.New("proxy lifecycle closed")) }

type lifecycleMessage struct {
	Type          string `json:"type"`
	Version       int    `json:"version"`
	BindingID     string `json:"binding_id,omitempty"`
	ThreadID      string `json:"thread_id,omitempty"`
	MemberID      string `json:"member_id,omitempty"`
	NativeSubject string `json:"native_subject,omitempty"`
	Drain         *bool  `json:"drain,omitempty"`
	Accepted      *bool  `json:"accepted,omitempty"`
	Graceful      *bool  `json:"graceful,omitempty"`
}

func (message lifecycleMessage) only(fields ...string) bool {
	allowed := make(map[string]bool, len(fields))
	for _, field := range fields {
		allowed[field] = true
	}
	return (allowed["type"] || message.Type == "") && (allowed["version"] || message.Version == 0) &&
		(allowed["binding_id"] || message.BindingID == "") && (allowed["thread_id"] || message.ThreadID == "") &&
		(allowed["member_id"] || message.MemberID == "") && (allowed["native_subject"] || message.NativeSubject == "") &&
		(allowed["drain"] || message.Drain == nil) && (allowed["accepted"] || message.Accepted == nil) &&
		(allowed["graceful"] || message.Graceful == nil)
}

func boolPointer(value bool) *bool { return &value }

func boundedDeadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(controlTimeout)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		return value
	}
	return deadline
}

func setConnectionDeadline(connection *net.UnixConn, ctx context.Context) error {
	if err := connection.SetWriteDeadline(boundedDeadline(ctx)); err != nil {
		return errors.New("set lifecycle write deadline")
	}
	return nil
}

func readEvidenceLine(reader *bufio.Reader, target any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) == 0 || len(line) > maximumEvidence {
		return errors.New("read bounded lifecycle message")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("decode lifecycle message")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode lifecycle trailing data")
	}
	return nil
}

func writeEvidenceLine(writer io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil || len(data)+1 > maximumEvidence {
		return errors.New("encode bounded lifecycle message")
	}
	payload := append(data, '\n')
	for len(payload) > 0 {
		written, err := writer.Write(payload)
		if err != nil {
			return errors.New("write lifecycle message")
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
		return errors.New("lifecycle runtime directory must be canonical and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("lifecycle runtime directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("lifecycle runtime directory has the wrong owner")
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
