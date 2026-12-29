// Package opencode owns the OpenCode managed-service control surface.
// Native conversation storage and authentication remain in OpenCode's normal
// user-owned locations; this process owns only the controller it launches.
package opencode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	AdapterID           = "opencode-service"
	SubjectNamespace    = "opencode"
	maximumStartupBytes = 4 << 10
	maximumResponse     = 1 << 20
	maximumCatalog      = 8 << 20
	maximumStderr       = 64 << 10
	maximumModels       = 128
	maximumVariants     = 8
)

var sessionIDPattern = regexp.MustCompile(`^ses_[A-Za-z0-9]{16,128}$`)

// ValidSessionID checks OpenCode's exact native session identifier format.
func ValidSessionID(value string) bool { return sessionIDPattern.MatchString(value) }

var ErrSessionNotFound = errors.New("exact OpenCode session not found")

type LaunchOptions struct {
	Executable  string
	Directory   string
	Environment []string
	CloseGrace  time.Duration
	// Trace, when set, receives a one-line note for the host log.
	Trace func(string)
}

type Location struct {
	Directory string `json:"directory"`
}

type ModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant,omitempty"`
}

// ModelOption is the bounded, UI-safe portion of OpenCode's live model
// catalog. Model is the exact provider/model reference accepted by Teamup;
// an empty Variants slice means that OpenCode exposes no named variant.
type ModelOption struct {
	ContextWindow *int64
	Model         string
	DisplayName   string
	Variants      []string
}

// ModelSwitchError distinguishes an HTTP rejection, which has definite no
// effect, from transport loss or failed post-effect verification.
type ModelSwitchError struct {
	DefiniteNoEffect bool
	err              error
}

func (failure *ModelSwitchError) Error() string { return failure.err.Error() }
func (failure *ModelSwitchError) Unwrap() error { return failure.err }

type Session struct {
	ID          string          `json:"id"`
	ParentID    string          `json:"parentID,omitempty"`
	Fork        json.RawMessage `json:"fork,omitempty"`
	ProjectID   string          `json:"projectID"`
	Agent       string          `json:"agent,omitempty"`
	Model       *ModelRef       `json:"model,omitempty"`
	Cost        json.RawMessage `json:"cost"`
	Tokens      json.RawMessage `json:"tokens"`
	Outcome     string          `json:"outcome,omitempty"`
	Time        json.RawMessage `json:"time"`
	Title       string          `json:"title,omitempty"`
	Location    Location        `json:"location"`
	Subpath     string          `json:"subpath,omitempty"`
	Metadata    json.RawMessage `json:"metadata,omitempty"`
	Permissions json.RawMessage `json:"permissions,omitempty"`
	Revert      json.RawMessage `json:"revert,omitempty"`
}

type CreateOptions struct {
	Title string
	Agent string
	Model *ModelRef
}

type Controller struct {
	cmd        *nativeprocess.Command
	stdin      io.WriteCloser
	workspace  string
	baseURL    *url.URL
	password   string
	client     *http.Client
	done       chan struct{}
	wait       chan error
	closeGrace time.Duration
	stderr     *boundedBuffer
	// exit is how the process ended; set before done is closed.
	exit      *nativeprocess.ProcessExit
	trace     func(string)
	closeOnce sync.Once
	closeErr  error
}

// ProcessIdentity returns the identity captured at launch.
func (controller *Controller) ProcessIdentity() nativeprocess.Identity {
	if controller == nil {
		return nativeprocess.Identity{}
	}
	return controller.cmd.Identity()
}

// ProcessID returns the launched native controller's PID, or zero before launch.
func (controller *Controller) ProcessID() int {
	if controller == nil || controller.cmd == nil {
		return 0
	}
	return controller.cmd.PID()
}

type startupLine struct {
	URL string `json:"url"`
}

// Launch starts an owned stdio-lifetime OpenCode server. OpenCode chooses an
// ephemeral loopback port and reports it as one bounded JSON startup record.
func Launch(ctx context.Context, options LaunchOptions) (_ *Controller, launchErr error) {
	started := false
	var processIdentity nativeprocess.Identity
	defer func() { launchErr = nativeprocess.WrapLaunchError(launchErr, started, processIdentity) }()
	if options.Executable == "" || !filepath.IsAbs(options.Executable) || filepath.Clean(options.Executable) != options.Executable {
		return nil, errors.New("canonical absolute OpenCode executable is required")
	}
	if options.Directory == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("canonical absolute OpenCode workspace is required")
	}
	closeGrace := options.CloseGrace
	if closeGrace <= 0 {
		closeGrace = 2 * time.Second
	}
	if closeGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	password, err := randomSecret()
	if err != nil {
		return nil, errors.New("generate OpenCode server password")
	}

	if options.Environment == nil {
		options.Environment = os.Environ()
	}
	cmd := nativeprocess.NewCommand(options.Executable, "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Dir = options.Directory
	cmd.Env = replaceEnvironment(options.Environment,
		"PWD", options.Directory,
		"OPENCODE_PASSWORD", password,
		"OPENCODE_SERVER_PASSWORD", "",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := nativeprocess.OwnStdout(cmd.Cmd)
	if err != nil {
		return nil, err
	}
	stderrBuffer := &boundedBuffer{limit: maximumStderr}
	stderrCapture, err := nativeprocess.CaptureStderr(cmd.Cmd, stderrBuffer)
	if err != nil {
		stdout.Abort()
		return nil, err
	}
	controller := &Controller{
		cmd: cmd, stdin: stdin, workspace: options.Directory, password: password,
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		done:   make(chan struct{}), wait: make(chan error, 1), closeGrace: closeGrace, stderr: stderrBuffer, trace: options.Trace,
	}
	if err = cmd.Start(); err != nil {
		stdout.Abort()
		stderrCapture.Abort()
		return nil, err
	}
	started = true
	stdout.Started()
	stderrCapture.Started()
	processIdentity = cmd.Identity()
	startup := make(chan startupResult, 1)
	readDone := make(chan struct{})
	go func() {
		line, readErr := readLine(stdout.Reader, maximumStartupBytes)
		if readErr == nil {
			controller.baseURL, readErr = parseStartup(line)
		}
		startup <- startupResult{url: controller.baseURL, err: readErr}
		_, _ = io.Copy(io.Discard, stdout.Reader)
		close(readDone)
	}()
	go func() {
		waitErr := cmd.Wait()
		nativeprocess.Drain([]<-chan struct{}{readDone, stderrCapture.Done()}, stdout.Close, stderrCapture.Close)
		controller.exit = &nativeprocess.ProcessExit{Wait: waitErr, Stderr: controller.stderr.String()}
		controller.wait <- waitErr
		close(controller.wait)
		close(controller.done)
	}()

	defer func() {
		if launchErr != nil {
			nativeprocess.WaitForCleanup(ctx, controller.stopFailedLaunch)
		}
	}()
	select {
	case result := <-startup:
		if result.err != nil {
			return nil, controller.EndedWith(ctx, result.err)
		}
	case <-controller.done:
		// The process ended without a startup line, even if a descendant keeps
		// its output open.
		return nil, controller.EndedWith(ctx, errServerClosedEarly)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return controller, nil
}

// Exit reports how the process ended once Done is closed, and nil before.
func (controller *Controller) Exit() *nativeprocess.ProcessExit {
	select {
	case <-controller.done:
		return controller.exit
	default:
		return nil
	}
}

// EndedWith returns err as the failure of a process that ended on its own (an
// exit with its standard error), and err unchanged when the process still
// runs or the caller's context ended first. An error that says the process's
// output ended means the exit is imminent, so it is waited for briefly.
func (controller *Controller) EndedWith(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	select {
	case <-controller.done:
		return controller.endedErr(err)
	default:
	}
	wait := time.Duration(0)
	if errors.Is(err, errServerClosedEarly) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		wait = 2 * nativeprocess.StderrDrainBound
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-controller.done:
		return controller.endedErr(err)
	case <-timer.C:
	}
	return err
}

// endedErr is err as the end of the process, once done is closed.
func (controller *Controller) endedErr(err error) error {
	if controller.exit == nil {
		return err
	}
	return &nativeprocess.ProcessExit{Wait: controller.exit.Wait, Stderr: controller.exit.Stderr, Err: err}
}

type startupResult struct {
	url *url.URL
	err error
}

func (controller *Controller) URL() string           { return controller.baseURL.String() }
func (controller *Controller) Done() <-chan struct{} { return controller.done }

func (controller *Controller) CreateSession(ctx context.Context, options CreateOptions) (Session, error) {
	body := map[string]any{
		"location": map[string]any{"directory": controller.workspace},
		// Full access, except the question tool: questions go to the user as
		// Teamup messages, and a native question form would wait unseen.
		"permissions": []map[string]string{{"action": "*", "resource": "*", "effect": "allow"}, {"action": "question", "resource": "*", "effect": "deny"}},
	}
	if options.Title != "" {
		body["title"] = options.Title
	}
	if options.Agent != "" {
		body["agent"] = options.Agent
	}
	if options.Model != nil {
		body["model"] = options.Model
	}
	var response struct {
		Data Session `json:"data"`
	}
	if err := controller.request(ctx, http.MethodPost, "/api/session", nil, body, &response); err != nil {
		return Session{}, err
	}
	if err := controller.validateSession(response.Data, ""); err != nil {
		return Session{}, err
	}
	return response.Data, nil
}

func (controller *Controller) GetSession(ctx context.Context, sessionID string) (Session, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return Session{}, errors.New("exact OpenCode session ID is required")
	}
	var response struct {
		Data Session `json:"data"`
	}
	path := "/api/session/" + url.PathEscape(sessionID)
	if err := controller.request(ctx, http.MethodGet, path, controller.locationQuery(), nil, &response); err != nil {
		var status *httpStatusError
		if errors.As(err, &status) && status.status == http.StatusNotFound {
			return Session{}, ErrSessionNotFound
		}
		return Session{}, err
	}
	if err := controller.validateSession(response.Data, sessionID); err != nil {
		return Session{}, err
	}
	return response.Data, nil
}

// MoveSession asks OpenCode to change the working directory of an existing
// exact-ID session. Acceptance may precede execution; callers must wait and
// read the session again before treating the move as complete.
func (controller *Controller) MoveSession(ctx context.Context, sessionID, directory string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return errors.New("exact OpenCode session ID is required")
	}
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
		return errors.New("canonical absolute OpenCode destination is required")
	}
	return controller.request(ctx, http.MethodPost, "/api/session/"+url.PathEscape(sessionID)+"/move", nil, map[string]string{"directory": directory}, nil)
}

// catalogPollInterval spaces catalog reads while a just-started server's
// catalog is still empty.
const catalogPollInterval = 250 * time.Millisecond

// catalogSettleBound and catalogDeadlineMargin bound the wait for a settled
// catalog : it ends 5 s after the call starts, or 2 s before the
// caller's deadline if that is earlier. The catalog settles in under a second
// in practice.
//
// They are variables only so tests can shorten them.
var (
	catalogSettleBound    = 5 * time.Second
	catalogDeadlineMargin = 2 * time.Second
)

// enabledCatalogKey identifies the set of enabled model references in a
// catalog read; it is empty when no model is enabled.
func enabledCatalogKey(data []json.RawMessage) string {
	var refs []string
	for _, raw := range data {
		var model struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
			Enabled    bool   `json:"enabled"`
		}
		if json.Unmarshal(raw, &model) == nil && model.Enabled {
			refs = append(refs, model.ProviderID+"/"+model.ID)
		}
	}
	sort.Strings(refs)
	return strings.Join(refs, "\n")
}

// ListModels returns enabled models from the exact workspace catalog. The
// server response is allowed to contain additive model metadata, but the
// identity, display name, and native variants exposed to Teamup are bounded.
//
// The answer is the set two reads in a row agree on; the
// caller's deadline (or catalogSettleBound without one) ends the wait.
//
// Decision: an empty catalog is read again until the caller's deadline.
// Serves: Add agent's model list and launches right after server start
// (owner, 2026-10-14: "model list is empty"). Evidence: OpenCode 2.0.22
// listed 0 models 36 ms after start and 9 at 1 s, live. Alternative: one
// read, which reported "no enabled models" for a working install. Cost: a
// catalog that is really empty answers within one poll interval of the
// caller's deadline; without a deadline it is read once, as before.
func (controller *Controller) ListModels(ctx context.Context) ([]ModelOption, error) {
	// OpenCode fills its catalog in stages (the first non-empty
	// answer, about 0.45 s after start, lacks every opencode-go model), so the
	// answer is the set two reads in a row agree on. One bound applies to
	// earlier of catalogSettleBound after the call starts and
	// catalogDeadlineMargin before the caller's deadline, so the caller's later
	// steps keep their time. One read is always made.
	bound := time.Now().Add(catalogSettleBound)
	if deadline, bounded := ctx.Deadline(); bounded && deadline.Add(-catalogDeadlineMargin).Before(bound) {
		bound = deadline.Add(-catalogDeadlineMargin)
	}
	var response, last catalogResponse
	previous, settled := "", false
	for {
		// Each read decodes into a fresh value, so a reply cannot inherit an
		// earlier reply's location (Codex review of fc895d01).
		response = catalogResponse{}
		if err := controller.readCatalog(ctx, &response); err != nil {
			// A read that ran into the caller's deadline after a model was
			// seen is the bound; the last non-empty read answers.
			if len(last.Data) > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				break
			}
			return nil, err
		}
		key := enabledCatalogKey(response.Data)
		if key != "" {
			last = response
			if key == previous {
				settled = true
				break
			}
		}
		previous = key
		wait := min(catalogPollInterval, time.Until(bound))
		if wait <= 0 {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			if len(last.Data) > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				break
			}
			// Cancellation is not an observed empty catalog.
			return nil, ctx.Err()
		case <-timer.C:
			continue
		}
		break
	}
	if !settled && len(last.Data) > 0 {
		response = last
		if controller.trace != nil {
			controller.trace("OpenCode's model catalog had not settled at its bound; answering its last read.")
		}
	}
	return modelOptions(response.Data)
}

// SessionActive reports whether the exact session currently owns a foreground
// drain in this manager-owned OpenCode process.
func (controller *Controller) SessionActive(ctx context.Context, sessionID string) (bool, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return false, errors.New("exact OpenCode session ID is required")
	}
	var response struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := controller.request(ctx, http.MethodGet, "/api/session/active", nil, nil, &response); err != nil {
		return false, err
	}
	_, active := response.Data[sessionID]
	return active, nil
}

// SwitchModel changes only the future provider-turn model selection of one
// exact session, then verifies the persisted native selection. It does not
// submit a prompt or replace the session.
func (controller *Controller) SwitchModel(ctx context.Context, sessionID string, model ModelRef) (Session, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return Session{}, &ModelSwitchError{DefiniteNoEffect: true, err: errors.New("exact OpenCode session ID is required")}
	}
	if !validModelRef(model) {
		return Session{}, &ModelSwitchError{DefiniteNoEffect: true, err: errors.New("valid bounded OpenCode model reference is required")}
	}
	body := map[string]any{"model": model}
	path := "/api/session/" + url.PathEscape(sessionID) + "/model"
	if err := controller.request(ctx, http.MethodPost, path, nil, body, nil); err != nil {
		var status *httpStatusError
		definite := errors.As(err, &status) && status.status >= 400 && status.status < 500
		return Session{}, &ModelSwitchError{DefiniteNoEffect: definite, err: err}
	}
	observed, err := controller.GetSession(ctx, sessionID)
	if err != nil {
		return Session{}, &ModelSwitchError{err: errors.New("OpenCode model switch could not be verified")}
	}
	if observed.Model == nil || !sameModelSelection(*observed.Model, model) {
		return Session{}, &ModelSwitchError{err: errors.New("OpenCode persisted a different model selection")}
	}
	return observed, nil
}

func sameModelSelection(observed, requested ModelRef) bool {
	return observed.ProviderID == requested.ProviderID && observed.ID == requested.ID &&
		normalizeDefaultVariant(observed.Variant) == normalizeDefaultVariant(requested.Variant)
}

func normalizeDefaultVariant(variant string) string {
	if variant == "default" {
		return ""
	}
	return variant
}

func (controller *Controller) DeleteSession(ctx context.Context, sessionID string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return errors.New("exact OpenCode session ID is required")
	}
	err := controller.request(ctx, http.MethodDelete, "/api/session/"+url.PathEscape(sessionID), controller.locationQuery(), nil, nil)
	var status *httpStatusError
	if errors.As(err, &status) && status.status == http.StatusNotFound {
		return nil // The exact session is already absent.
	}
	return err
}

func (controller *Controller) Close(ctx context.Context) error {
	controller.closeOnce.Do(func() {
		_ = controller.stdin.Close()
		grace := time.NewTimer(controller.closeGrace)
		defer grace.Stop()
		select {
		case <-controller.done:
			controller.closeErr = normalizeWait(<-controller.wait)
			return
		case <-ctx.Done():
			controller.abort()
			controller.closeErr = ctx.Err()
		case <-grace.C:
			controller.abort()
			controller.closeErr = errors.New("OpenCode server did not stop within its grace period")
		}
		select {
		case <-controller.done:
		case <-time.After(500 * time.Millisecond):
			if !nativeprocess.TerminateEndsGroup {
				_ = controller.cmd.Kill()
				<-controller.done
			}
		}
	})
	return controller.closeErr
}

func (controller *Controller) abort() {
	if controller.cmd.PID() == 0 {
		return
	}
	_ = controller.cmd.Terminate()
}

func (controller *Controller) stopFailedLaunch() {
	_ = controller.stdin.Close()
	controller.abort()
	select {
	case <-controller.done:
	case <-time.After(500 * time.Millisecond):
		if !nativeprocess.TerminateEndsGroup {
			if controller.cmd.PID() != 0 {
				_ = controller.cmd.Kill()
			}
			<-controller.done
		}
	}
}

func (controller *Controller) validateSession(session Session, expected string) error {
	if !sessionIDPattern.MatchString(session.ID) || (expected != "" && session.ID != expected) || session.ParentID != "" ||
		session.ProjectID == "" || (expected == "" && session.Location.Directory != controller.workspace) {
		return errors.New("OpenCode returned a mismatched root session")
	}
	return nil
}

func (controller *Controller) locationQuery() url.Values {
	query := make(url.Values)
	query.Set("location[directory]", controller.workspace)
	return query
}

func (controller *Controller) request(ctx context.Context, method, path string, query url.Values, body any, output any) error {
	return controller.requestBounded(ctx, method, path, query, body, output, maximumResponse)
}

func (controller *Controller) requestBounded(ctx context.Context, method, path string, query url.Values, body any, output any, maximum int) error {
	return controller.requestBoundedStatus(ctx, method, path, query, body, output, maximum, 0, false)
}

// expectedStatus zero preserves the general API's successful 2xx responses.
func (controller *Controller) requestBoundedStatus(ctx context.Context, method, path string, query url.Values, body any, output any, maximum, expectedStatus int, readRefusal bool) error {
	endpoint := *controller.baseURL
	endpoint.Path = path
	endpoint.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint.String(), reader)
	if err != nil {
		return err
	}
	request.SetBasicAuth("opencode", controller.password)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := controller.client.Do(request)
	if err != nil {
		return errors.New("OpenCode API request failed")
	}
	defer response.Body.Close()
	if (expectedStatus != 0 && response.StatusCode != expectedStatus) || response.StatusCode < 200 || response.StatusCode >= 300 {
		failure := &httpStatusError{status: response.StatusCode}
		if readRefusal && response.StatusCode >= http.StatusBadRequest {
			failure.message = commandRefusalMessage(response.Body)
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, int64(maximum)))
		}
		return failure
	}
	if output == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, int64(maximum)))
		return err
	}
	limited := io.LimitReader(response.Body, int64(maximum)+1)
	data, err := io.ReadAll(limited)
	if err != nil || len(data) > maximum {
		return errors.New("OpenCode API response exceeded its bound")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return errors.New("OpenCode API returned an invalid response")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("OpenCode API response contained trailing data")
	}
	return nil
}

type httpStatusError struct {
	status  int
	message string
}

func (failure *httpStatusError) Error() string {
	if failure.message != "" {
		return failure.message
	}
	return fmt.Sprintf("OpenCode API returned HTTP %d", failure.status)
}

func validCatalogText(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\x00\r\n\t #")
}

func validDisplayText(value string, maximum int) bool {
	return value != "" && len(value) <= maximum && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\x00\r\n\t")
}

func validModelRef(model ModelRef) bool {
	return validCatalogText(model.ProviderID, 64) && validCatalogText(model.ID, 128) &&
		validCatalogText(model.ProviderID+"/"+model.ID, 128) &&
		(model.Variant == "" || validCatalogText(model.Variant, 64))
}

func parseStartup(line []byte) (*url.URL, error) {
	var startup startupLine
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&startup); err != nil {
		return nil, errors.New("OpenCode server returned invalid startup evidence")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("OpenCode server startup evidence contained trailing data")
	}
	parsed, err := url.Parse(startup.URL)
	if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "127.0.0.1" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("OpenCode server did not bind exact IPv4 loopback")
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, errors.New("OpenCode server returned an invalid port")
	}
	return parsed, nil
}

var errServerClosedEarly = errors.New("OpenCode server closed before startup evidence")

func readLine(reader io.Reader, maximum int) ([]byte, error) {
	buffered := bufio.NewReaderSize(reader, 1024)
	var line []byte
	for {
		part, prefix, err := buffered.ReadLine()
		if err != nil {
			return nil, errServerClosedEarly
		}
		if len(line)+len(part) > maximum {
			return nil, errors.New("OpenCode server startup evidence exceeded its bound")
		}
		line = append(line, part...)
		if !prefix {
			return line, nil
		}
	}
}

func randomSecret() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func replaceEnvironment(environment []string, pairs ...string) []string {
	replacements := make(map[string]string, len(pairs)/2)
	for index := 0; index < len(pairs); index += 2 {
		replacements[pairs[index]] = pairs[index+1]
	}
	result := make([]string, 0, len(environment)+len(replacements))
	seen := make(map[string]bool, len(replacements))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if value, replace := replacements[name]; replace {
			if !seen[name] && value != "" {
				result = append(result, name+"="+value)
			}
			seen[name] = true
			continue
		}
		result = append(result, entry)
	}
	for name, value := range replacements {
		if !seen[name] && value != "" {
			result = append(result, name+"="+value)
		}
	}
	return result
}

func normalizeWait(err error) error {
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 0 {
		return nil
	}
	return errors.New("OpenCode server exited unsuccessfully")
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

// Write keeps the last limit bytes written.
func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	buffer.data = append(buffer.data, value...)
	if len(buffer.data) > buffer.limit {
		buffer.data = append([]byte(nil), buffer.data[len(buffer.data)-buffer.limit:]...)
	}
	return len(value), nil
}

func (buffer *boundedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return string(buffer.data)
}

type catalogResponse struct {
	Location Location          `json:"location"`
	Data     []json.RawMessage `json:"data"`
}

// readCatalog makes one read of the workspace's model catalog.
func (controller *Controller) readCatalog(ctx context.Context, response *catalogResponse) error {
	if err := controller.requestBounded(ctx, http.MethodGet, "/api/model", controller.locationQuery(), nil, response, maximumCatalog); err != nil {
		return err
	}
	if response.Location.Directory != controller.workspace {
		return errors.New("OpenCode returned a mismatched model catalog location")
	}
	return nil
}

// ReadModels makes one read of the catalog and returns its enabled models,
// without waiting for the catalog to settle : the caller that waits
// for one provider to appear reads again itself.
func (controller *Controller) ReadModels(ctx context.Context) ([]ModelOption, error) {
	var response catalogResponse
	if err := controller.readCatalog(ctx, &response); err != nil {
		return nil, err
	}
	return modelOptions(response.Data)
}

// modelOptions turns a catalog's entries into the bounded list Teamup uses.
func modelOptions(data []json.RawMessage) ([]ModelOption, error) {
	result := make([]ModelOption, 0, min(len(data), maximumModels))
	seen := make(map[string]bool)
	for _, raw := range data {
		var model struct {
			ID         string `json:"id"`
			ProviderID string `json:"providerID"`
			Name       string `json:"name"`
			Enabled    bool   `json:"enabled"`
			Limit      struct {
				Context *int64 `json:"context"`
			} `json:"limit"`
			Variants []struct {
				ID string `json:"id"`
			} `json:"variants"`
		}
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, errors.New("OpenCode returned a malformed model catalog entry")
		}
		if !model.Enabled {
			continue
		}
		modelRef := model.ProviderID + "/" + model.ID
		if !validCatalogText(model.ProviderID, 64) || !validCatalogText(model.ID, 128) ||
			!validCatalogText(modelRef, 128) || !validDisplayText(model.Name, 256) || seen[modelRef] {
			return nil, errors.New("OpenCode returned an invalid or duplicate enabled model")
		}
		if len(model.Variants) > maximumVariants {
			return nil, errors.New("OpenCode returned too many variants for one model")
		}
		variants := make([]string, 0, min(len(model.Variants), maximumVariants))
		variantSeen := make(map[string]bool)
		for _, variant := range model.Variants {
			if !validCatalogText(variant.ID, 64) || variantSeen[variant.ID] {
				return nil, errors.New("OpenCode returned an invalid or duplicate model variant")
			}
			variants = append(variants, variant.ID)
			variantSeen[variant.ID] = true
		}
		if len(result) == maximumModels {
			return nil, errors.New("OpenCode returned too many enabled models")
		}
		if model.Limit.Context != nil && *model.Limit.Context <= 0 {
			model.Limit.Context = nil
		}
		result = append(result, ModelOption{Model: modelRef, DisplayName: model.Name, Variants: variants, ContextWindow: model.Limit.Context})
		seen[modelRef] = true
	}
	return result, nil
}
