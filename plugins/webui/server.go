package webui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// minimumIdleTimeout is the core's lowest allowed idle_timeout_ms (10 s). The
// launcher cannot read the configured value, so a connected tab pulses a use
// every third of this minimum, which keeps the room awake under any setting.
const minimumIdleTimeout = 10 * time.Second

const (
	browserCookieNamePrefix = "teamup_webui_session_"
	bootstrapSecretBytes    = 32
	maximumBrowserBodyBytes = 8 << 20
)

// Options configure one Web UI client. The client never stops on its own:
// it runs until its context ends (Ctrl-C) or an explicit stop.
type Options struct {
	HeartbeatInterval time.Duration
	// ActivityInterval paces the use pulses sent while a tab is connected.
	ActivityInterval time.Duration
	ShutdownTimeout  time.Duration
	Entropy          io.Reader
	OpenBrowser      func(context.Context, string) error
	// Wake starts the on-demand project server when a human using the Web UI
	// finds it stopped; nil never wakes it.
	Wake func(context.Context) error
	// Output receives the startup information (address and sign-in link)
	// and notices; nil discards them.
	Output io.Writer
	// Listen is the HOST:PORT to bind. Empty binds an unguessable port on
	// IPv4 loopback. A wildcard host (0.0.0.0, [::]) accepts any host name on
	// that port; any other address accepts only itself as the Host.
	Listen string
}

func (options *Options) defaults() {
	if options.HeartbeatInterval <= 0 {
		options.HeartbeatInterval = 30 * time.Second
	}
	if options.ActivityInterval <= 0 {
		options.ActivityInterval = minimumIdleTimeout / 3
	}
	if options.ShutdownTimeout <= 0 {
		options.ShutdownTimeout = 3 * time.Second
	}
	if options.Entropy == nil {
		options.Entropy = rand.Reader
	}
}

type launcher struct {
	bootstrap ClientBootstrap
	options   Options
	core      *coreClient

	server   *http.Server
	listener net.Listener
	host     string // host:port used in the printed link
	listen   string // the bound address as the listener reports it
	port     string
	anyHost  bool
	loopback bool
	aliases  map[string]bool

	mu                sync.Mutex
	configMu          sync.Mutex
	launchSecret      string
	browserPath       string
	browserCookieName string
	browserCookie     string
	csrfToken         string
	// signedIn is set by the first sign-in, which opens the room session;
	// the sign-in link stays valid until the launcher stops.
	signedIn       bool
	liveTabs       int
	activityCancel context.CancelFunc
	tabConnected   chan struct{}
	stopping       bool
	stopOnce       sync.Once
	stop           chan struct{}
	// stopped ends with stop; proxied core requests (notably the browser's
	// event stream) are bound to it so shutdown does not wait them out.
	stopped         context.Context
	stopCancel      context.CancelFunc
	heartbeatCancel context.CancelFunc
}

func newLauncher(bootstrap ClientBootstrap, options Options) (*launcher, error) {
	options.defaults()
	launchSecret, err := randomToken(options.Entropy)
	if err != nil {
		return nil, fmt.Errorf("create browser launch secret: %w", err)
	}
	browserCookie, err := randomToken(options.Entropy)
	if err != nil {
		return nil, fmt.Errorf("create browser session: %w", err)
	}
	csrfToken, err := randomToken(options.Entropy)
	if err != nil {
		return nil, fmt.Errorf("create CSRF token: %w", err)
	}
	browserNamespace, err := randomToken(options.Entropy)
	if err != nil {
		return nil, fmt.Errorf("create browser path namespace: %w", err)
	}
	stopped, stopCancel := context.WithCancel(context.Background())
	return &launcher{
		bootstrap: bootstrap, options: options, core: newCoreClient(bootstrap.SocketPath, options.Wake),
		launchSecret: launchSecret, browserPath: "/" + browserNamespace, browserCookie: browserCookie, csrfToken: csrfToken,
		stop: make(chan struct{}), tabConnected: make(chan struct{}, 1),
		stopped: stopped, stopCancel: stopCancel,
	}, nil
}

func randomToken(entropy io.Reader) (string, error) {
	buffer := make([]byte, bootstrapSecretBytes)
	if _, err := io.ReadFull(entropy, buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func (launcher *launcher) start() (string, <-chan error, error) {
	listener, err := launcher.bind()
	if err != nil {
		return "", nil, err
	}
	tcpAddress := listener.Addr().(*net.TCPAddr)
	launcher.listener = listener
	launcher.listen = listener.Addr().String()
	launcher.port = strconv.Itoa(tcpAddress.Port)
	launcher.aliases = map[string]bool{normalAuthority(launcher.listen): true}
	launcher.host = launcher.listen
	launcher.loopback = tcpAddress.IP.IsLoopback()
	if tcpAddress.IP.IsUnspecified() {
		launcher.anyHost = true
		launcher.host = net.JoinHostPort("127.0.0.1", launcher.port)
	} else if requested, _, splitErr := net.SplitHostPort(launcher.options.Listen); splitErr == nil && requested != "" {
		// The name the user asked for (for example localhost) is also its host.
		launcher.aliases[normalAuthority(net.JoinHostPort(requested, launcher.port))] = true
	}
	launcher.browserCookieName = browserCookieNamePrefix + fmt.Sprint(tcpAddress.Port)
	launcher.server = &http.Server{
		Handler:           launcher,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       75 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
	activityContext, activityCancel := context.WithCancel(context.Background())
	launcher.mu.Lock()
	launcher.activityCancel = activityCancel
	launcher.mu.Unlock()
	go launcher.activityLoop(activityContext)
	serveErrors := make(chan error, 1)
	go func() {
		err := launcher.server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErrors <- err
	}()
	return "http://" + launcher.host + launcher.browserPath + "/#" + launcher.launchSecret, serveErrors, nil
}

// bind opens the listener: by default an unguessable port on exact IPv4
// loopback, otherwise exactly the address the user asked for.
func (launcher *launcher) bind() (net.Listener, error) {
	if launcher.options.Listen == "" {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen on IPv4 loopback: %w", err)
		}
		if address, ok := listener.Addr().(*net.TCPAddr); !ok || !address.IP.Equal(net.IPv4(127, 0, 0, 1)) {
			_ = listener.Close()
			return nil, errors.New("listener did not bind exact IPv4 loopback")
		}
		return listener, nil
	}
	if _, _, err := net.SplitHostPort(launcher.options.Listen); err != nil {
		return nil, fmt.Errorf("--listen %q must be HOST:PORT: %w", launcher.options.Listen, err)
	}
	listener, err := net.Listen("tcp", launcher.options.Listen)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", launcher.options.Listen, err)
	}
	return listener, nil
}

// acceptsHost reports whether a request's Host names this listener. The
// browser's Origin must then be the same host (see sameOrigin).
func (launcher *launcher) acceptsHost(host string) bool {
	normal := normalAuthority(host)
	if launcher.anyHost {
		_, port, err := net.SplitHostPort(normal)
		return err == nil && port == launcher.port
	}
	return launcher.aliases[normal]
}

// normalAuthority puts an HTTP authority in the form browsers send: host
// names are case-insensitive and the default port 80 may be omitted, so it
// lowercases the host and makes the port explicit. Malformed input is
// returned unchanged and then matches nothing.
func normalAuthority(authority string) string {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		if strings.Contains(authority, ":") && !strings.HasPrefix(authority, "[") {
			return authority
		}
		host, port = strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]"), "80"
	}
	if host == "" {
		return authority
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

// sameOrigin reports whether the request's Origin is this request's own Host
// over http, compared as browsers serialize it. allowAbsent accepts a request
// without an Origin header.
func sameOrigin(request *http.Request, allowAbsent bool) bool {
	value := request.Header.Get("Origin")
	if value == "" {
		return allowAbsent
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "http" || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" {
		return false
	}
	return normalAuthority(parsed.Host) == normalAuthority(request.Host)
}

func (launcher *launcher) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setBrowserSecurityHeaders(writer.Header())
	if !launcher.acceptsHost(request.Host) {
		http.Error(writer, "invalid request host", http.StatusMisdirectedRequest)
		return
	}
	prefix := launcher.browserPath + "/"
	if !strings.HasPrefix(request.URL.Path, prefix) {
		http.NotFound(writer, request)
		return
	}
	localPath := "/" + strings.TrimPrefix(request.URL.Path, prefix)
	switch {
	case request.Method == http.MethodGet && localPath == "/" && request.URL.RawQuery == "":
		launcher.serveAsset(writer, "assets/index.html", "text/html; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.js" && request.URL.RawQuery == "":
		launcher.serveAsset(writer, "assets/app.js", "text/javascript; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.css" && request.URL.RawQuery == "":
		launcher.serveAsset(writer, "assets/app.css", "text/css; charset=utf-8")
	case request.Method == http.MethodPost && localPath == "/bootstrap" && request.URL.RawQuery == "":
		launcher.browserBootstrap(writer, request)
	case request.Method == http.MethodGet && localPath == "/browser-session" && request.URL.RawQuery == "":
		launcher.browserSession(writer, request)
	case request.Method == http.MethodGet && localPath == "/browser-presence" && request.URL.RawQuery == "":
		launcher.browserPresence(writer, request)
	case (request.Method == http.MethodGet || request.Method == http.MethodPut) && localPath == "/avatars" && request.URL.RawQuery == "":
		launcher.serveAvatars(writer, request)
	case (request.Method == http.MethodGet || request.Method == http.MethodPut) && localPath == "/project" && request.URL.RawQuery == "":
		launcher.serveProject(writer, request)
	case strings.HasPrefix(localPath, "/api/"):
		launcher.proxyAPI(writer, request, localPath)
	default:
		http.NotFound(writer, request)
	}
}

func setBrowserSecurityHeaders(header http.Header) {
	// data: images are the generated member avatars; message Markdown renders no images.
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'; worker-src 'none'")
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}

func (launcher *launcher) serveAsset(writer http.ResponseWriter, name, contentType string) {
	data, err := assets.ReadFile(name)
	if err != nil {
		http.Error(writer, "asset unavailable", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", contentType)
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
}

func (launcher *launcher) browserBootstrap(writer http.ResponseWriter, request *http.Request) {
	if !sameOrigin(request, false) || !isJSON(request.Header.Get("Content-Type")) {
		http.Error(writer, "invalid bootstrap request", http.StatusForbidden)
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 2048)
	var document struct {
		Secret string `json:"secret"`
	}
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || requireJSONEOF(decoder) != nil {
		http.Error(writer, "invalid bootstrap request", http.StatusBadRequest)
		return
	}

	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	if launcher.stopping || !sameToken(document.Secret, launcher.launchSecret) {
		http.Error(writer, "invalid bootstrap request", http.StatusForbidden)
		return
	}
	// The link can be opened again (another tab, another browser); only the
	// first sign-in opens the room session that all tabs share.
	if !launcher.signedIn {
		bootstrapContext, cancel := context.WithTimeout(request.Context(), 5*time.Second)
		err := launcher.core.bootstrapOperator(bootstrapContext)
		cancel()
		if err != nil {
			http.Error(writer, "project room unavailable", http.StatusBadGateway)
			return
		}
		launcher.signedIn = true
		heartbeatContext, heartbeatCancel := context.WithCancel(context.Background())
		launcher.heartbeatCancel = heartbeatCancel
		go launcher.core.heartbeatLoop(heartbeatContext, launcher.options.HeartbeatInterval)
	}

	http.SetCookie(writer, &http.Cookie{
		Name: launcher.browserCookieName, Value: launcher.browserCookie, Path: launcher.browserPath + "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	writeBrowserJSON(writer, map[string]string{"csrf_token": launcher.csrfToken})
}

func (launcher *launcher) browserSession(writer http.ResponseWriter, request *http.Request) {
	if !launcher.authenticatedBrowser(request) {
		http.Error(writer, "browser session unavailable", http.StatusUnauthorized)
		return
	}
	writeBrowserJSON(writer, map[string]string{"csrf_token": launcher.csrfToken})
}

// browserPresence is a launcher-local stream that tells an open tab the
// client is still running. It deliberately does not depend on the core Unix
// server, so a tab can tell "client gone" from "room temporarily unavailable".
// It no longer keeps the client alive: the client never stops on its own.
func (launcher *launcher) browserPresence(writer http.ResponseWriter, request *http.Request) {
	if !launcher.authenticatedBrowser(request) {
		http.Error(writer, "browser session unavailable", http.StatusUnauthorized)
		return
	}
	if !sameOrigin(request, true) {
		http.Error(writer, "invalid browser presence origin", http.StatusForbidden)
		return
	}
	flusher, ok := writer.(http.Flusher)
	if !ok {
		http.Error(writer, "browser presence streaming is unavailable", http.StatusInternalServerError)
		return
	}
	launcher.tabOpened()
	defer launcher.tabClosed()
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("X-Accel-Buffering", "no")
	writer.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(writer, "event: browser.presence\ndata: {}\n\n")
	flusher.Flush()
	select {
	case <-request.Context().Done():
	case <-launcher.stop:
	}
}

func writeBrowserJSON(writer http.ResponseWriter, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(writer).Encode(value)
}

func isJSON(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && mediaType == "application/json"
}

func sameToken(left, right string) bool {
	return len(left) == len(right) && subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func (launcher *launcher) authenticatedBrowser(request *http.Request) bool {
	var value string
	count := 0
	for _, cookie := range request.Cookies() {
		if cookie.Name == launcher.browserCookieName {
			value = cookie.Value
			count++
		}
	}
	launcher.mu.Lock()
	ready := launcher.signedIn && !launcher.stopping
	launcher.mu.Unlock()
	return ready && count == 1 && sameToken(value, launcher.browserCookie)
}

func (launcher *launcher) proxyAPI(writer http.ResponseWriter, request *http.Request, localPath string) {
	if !launcher.authenticatedBrowser(request) {
		http.Error(writer, "browser session unavailable", http.StatusUnauthorized)
		return
	}
	corePath := strings.TrimPrefix(localPath, "/api")
	isSSE, allowed := browserRouteAllowed(request.Method, corePath, request.URL.RawPath)
	if !allowed {
		http.Error(writer, "route is not available to the browser", http.StatusNotFound)
		return
	}
	// Decision: explicit human use has a browser-local session:use path.
	// Serves: status choices work with URL content filters. Evidence: Ghostery
	// blocked the browser activity request. Alternative: rename core's route,
	// which needlessly changes every client. Cost: one fixed proxy translation;
	// the core endpoint, intent and mutation checks remain unchanged.
	if corePath == "/v1/session:use" {
		corePath = "/v1/activity"
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		if !sameOrigin(request, false) || !sameToken(request.Header.Get("X-Teamup-CSRF"), launcher.csrfToken) {
			http.Error(writer, "invalid mutation origin or CSRF token", http.StatusForbidden)
			return
		}
	}
	if isSSE && !sameOrigin(request, true) {
		http.Error(writer, "invalid event-stream origin", http.StatusForbidden)
		return
	}
	// Multipart messages stream to core, which owns configured file/count
	// limits. Applying the JSON cap here would silently lower those limits.
	mediaType, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if request.Method != http.MethodPost || corePath != "/v1/messages" || mediaType != "multipart/form-data" {
		request.Body = http.MaxBytesReader(writer, request.Body, maximumBrowserBodyBytes)
	}
	headers := make(http.Header)
	for _, name := range []string{"Content-Type", "Idempotency-Key", "If-Match", "Last-Event-ID"} {
		if value := request.Header.Get(name); value != "" {
			headers.Set(name, value)
		}
	}
	if isSSE {
		headers.Set("Accept", "text/event-stream")
	}
	upstreamPath := corePath
	if request.URL.RawQuery != "" {
		upstreamPath += "?" + request.URL.RawQuery
	}
	// A browser read, the poll, the event stream and the acknowledgment of
	// presented mail and status PUTs are passive; other writes are uses.
	// Explicit acknowledgment and manual status record /v1/activity first.
	intent := intentUse
	if request.Method == http.MethodGet || request.Method == http.MethodHead || passiveBrowserWrite(request.Method, corePath) {
		intent = intentPassive
	}
	// A bodiless request stays bodiless upstream: the core refuses any body on
	// /v1/activity, and a wrapped empty body would be sent chunked.
	var body io.Reader = request.Body
	if request.ContentLength == 0 {
		body = nil
	}
	upstreamContext, cancelUpstream := context.WithCancel(request.Context())
	defer cancelUpstream()
	stopUpstream := context.AfterFunc(launcher.stopped, cancelUpstream)
	defer stopUpstream()
	response, err := launcher.core.authorizedRequest(upstreamContext, request.Method, upstreamPath, body, headers, intent)
	if err != nil {
		var requestError *coreRequestError
		outcome := "unknown"
		if errors.As(err, &requestError) && !requestError.mayHaveReachedCore {
			outcome = "not-sent"
		}
		writer.Header().Set("X-Teamup-Proxy-Admission", outcome)
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{
			"code": "upstream_unavailable", "message": "The project room did not return a response.",
		}})
		return
	}
	defer response.Body.Close()
	copySafeResponseHeaders(writer.Header(), response.Header)
	writer.WriteHeader(response.StatusCode)
	if isSSE && response.StatusCode == http.StatusOK && strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		copySSE(writer, response.Body)
		return
	}
	_, _ = io.Copy(writer, response.Body)
}

func copySafeResponseHeaders(destination, source http.Header) {
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Disposition", "ETag", "Last-Modified", "Retry-After", "Cache-Control", "X-Content-Type-Options"} {
		if len(source.Values(name)) > 0 {
			destination.Del(name)
		}
		for _, value := range source.Values(name) {
			destination.Add(name, value)
		}
	}
}

func copySSE(writer http.ResponseWriter, reader io.Reader) {
	flusher, ok := writer.(http.Flusher)
	if !ok {
		return
	}
	buffer := make([]byte, 16<<10)
	for {
		count, err := reader.Read(buffer)
		if count > 0 {
			if _, writeErr := writer.Write(buffer[:count]); writeErr != nil {
				return
			}
			flusher.Flush()
		}
		if err != nil {
			return
		}
	}
}

// tabOpened records a live browser connection, a human using the Web UI, and
// asks for an immediate use pulse so a stopped on-demand server wakes now.
func (launcher *launcher) tabOpened() {
	launcher.mu.Lock()
	launcher.liveTabs++
	launcher.mu.Unlock()
	select {
	case launcher.tabConnected <- struct{}{}:
	default:
	}
}

func (launcher *launcher) tabClosed() {
	launcher.mu.Lock()
	if launcher.liveTabs > 0 {
		launcher.liveTabs--
	}
	launcher.mu.Unlock()
}

func (launcher *launcher) tabLive() bool {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	return launcher.liveTabs > 0 && !launcher.stopping
}

// activityLoop posts a use while any tab is connected, at once when a tab
// connects and then every ActivityInterval, so the on-demand room stays awake
// (and wakes if it stopped). Without a live tab it sends nothing. It ends with
// ctx, which shutdown cancels.
func (launcher *launcher) activityLoop(ctx context.Context) {
	ticker := time.NewTicker(launcher.options.ActivityInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-launcher.tabConnected:
		}
		if !launcher.tabLive() {
			continue
		}
		pulseContext, cancel := context.WithTimeout(ctx, launcher.options.ActivityInterval+minimumIdleTimeout)
		_ = launcher.core.activity(pulseContext)
		cancel()
	}
}

func (launcher *launcher) requestStop() {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	launcher.stopLocked()
}

// stopLocked marks the launcher stopping and closes stop exactly once. Only
// an explicit stop or shutdown calls it: the launcher never stops on its own.
func (launcher *launcher) stopLocked() {
	launcher.stopOnce.Do(func() {
		launcher.stopping = true
		close(launcher.stop)
		launcher.stopCancel()
	})
}

func (launcher *launcher) shutdown() error {
	launcher.requestStop()
	launcher.mu.Lock()
	if launcher.activityCancel != nil {
		launcher.activityCancel()
	}
	if launcher.heartbeatCancel != nil {
		launcher.heartbeatCancel()
	}
	launcher.mu.Unlock()

	var shutdownErr error
	if launcher.server != nil {
		// Stop accepting keep-alive reuse before the graceful drain. Without
		// this, a connection transitioning from idle to its next read can race
		// Shutdown's idle snapshot and consume the entire bounded deadline.
		launcher.server.SetKeepAlivesEnabled(false)
		ctx, cancel := context.WithTimeout(context.Background(), launcher.options.ShutdownTimeout)
		shutdownErr = launcher.server.Shutdown(ctx)
		cancel()
		if shutdownErr != nil {
			// A bounded graceful drain is best effort. Once its deadline wins,
			// force-close the exact listener/connections owned by this process;
			// successful forced cleanup is still a successful shutdown.
			if closeErr := launcher.server.Close(); closeErr == nil || errors.Is(closeErr, http.ErrServerClosed) {
				shutdownErr = nil
			} else {
				shutdownErr = errors.Join(fmt.Errorf("stop browser server: %w", shutdownErr), closeErr)
			}
		}
	}
	closeContext, cancel := context.WithTimeout(context.Background(), launcher.options.ShutdownTimeout)
	closeErr := launcher.core.close(closeContext)
	cancel()
	if closeErr != nil {
		closeErr = fmt.Errorf("close Teamup operator session: %w", closeErr)
	}
	return errors.Join(shutdownErr, closeErr)
}

// passiveBrowserWrite reports the browser writes that are not a use: the
// mailbox acknowledgment (a drain finalizer) and human status. A manual
// status selection records activity separately; timers never wake the core.
func passiveBrowserWrite(method, route string) bool {
	if method == http.MethodPut && route == "/v1/session/human-status" {
		return true
	}
	return method == http.MethodPost && strings.HasPrefix(route, "/v1/members/") && strings.HasSuffix(route, "/inbox:acknowledge") &&
		strings.Count(route, "/") == 4
}

// messageReactionsRoute is /v1/messages/{message_id}/reactions, which the
// browser reads (GET), adds to (POST) and removes from (DELETE with a JSON
// body).
func messageReactionsRoute(segments []string) bool {
	return len(segments) == 3 && segments[0] == "messages" && segments[1] != "" && segments[2] == "reactions"
}

// questionBatchActionRoute is /v1/messages/{message_id}/question-batch:submit
// or :withdraw, which the browser posts to answer or withdraw a Q&A batch.
func questionBatchActionRoute(segments []string) bool {
	return len(segments) == 3 && segments[0] == "messages" && segments[1] != "" &&
		(segments[2] == "question-batch:submit" || segments[2] == "question-batch:withdraw")
}

func browserRouteAllowed(method, route, rawPath string) (bool, bool) {
	if rawPath != "" || !strings.HasPrefix(route, "/v1/") || path.Clean(route) != route || strings.Contains(route, "//") {
		return false, false
	}
	segments := strings.Split(strings.TrimPrefix(route, "/v1/"), "/")
	if method == http.MethodPut && route == "/v1/session/human-status" {
		return false, true
	}
	if len(segments) == 0 {
		return false, false
	}
	if method == http.MethodGet {
		switch segments[0] {
		case "project":
			return false, len(segments) == 1 || len(segments) == 2 && segments[1] == "limits"
		case "snapshot":
			return false, len(segments) == 1
		case "events":
			return len(segments) == 1, len(segments) == 1
		case "members":
			return false, len(segments) == 1 || len(segments) == 2 ||
				(len(segments) == 3 && (segments[2] == "inbox" || segments[2] == "delivery-fence" || segments[2] == "dismissal" || segments[2] == "question-batches")) ||
				(len(segments) == 4 && ((segments[2] == "inbox" && segments[3] == "summary") || (segments[2] == "notices" && segments[3] != "")))
		case "channels":
			return false, len(segments) == 1 || len(segments) == 2 ||
				(len(segments) == 3 && (segments[2] == "cohort" || segments[2] == "instructions"))
		case "messages":
			return false, len(segments) == 1 || len(segments) == 2 || messageReactionsRoute(segments)
		case "plugins", "services", "service-commands", "attachments":
			return false, len(segments) == 1 || len(segments) == 2
		}
	}
	if method == http.MethodDelete {
		return false, len(segments) == 2 && segments[0] == "attachments" && segments[1] != "" || messageReactionsRoute(segments)
	}
	if method == http.MethodPatch {
		return false, len(segments) == 2 && (segments[0] == "members" || segments[0] == "channels")
	}
	if method == http.MethodPut {
		return false, (len(segments) == 3 && segments[0] == "members" && segments[2] == "profile") ||
			(len(segments) == 3 && segments[0] == "channels" && (segments[2] == "cohort" || segments[2] == "instructions")) ||
			(len(segments) == 3 && segments[0] == "plugins" && segments[2] == "enablement")
	}
	if method == http.MethodPost {
		if len(segments) == 1 && (segments[0] == "channels" || segments[0] == "messages" || segments[0] == "session:use") {
			return false, true
		}
		if len(segments) == 3 && segments[0] == "services" && segments[2] == "commands" {
			return false, true
		}
		if messageReactionsRoute(segments) || questionBatchActionRoute(segments) {
			return false, true
		}
		if len(segments) == 3 && segments[0] == "members" && segments[2] == "inbox:acknowledge" {
			return false, true
		}
		if len(segments) == 2 {
			resource, action, found := strings.Cut(segments[1], ":")
			if !found || resource == "" {
				return false, false
			}
			switch segments[0] {
			case "members":
				return false, action == "dismiss" || action == "detach-current-session" ||
					action == "fence-deliveries" || action == "release-deliveries" || action == "recover-deliveries"
			case "channels":
				return false, action == "archive" || action == "delete"
			case "plugins":
				return false, action == "disable" || action == "run" || action == "stop" || action == "restart"
			case "service-commands":
				return false, action == "cancel"
			}
		}
	}
	return false, false
}
