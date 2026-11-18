package webui

import (
	"bytes"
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
	"regexp"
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
	browserCookieNamePrefix = "teamup_webui_"
	randomTokenBytes        = 32
	maximumBrowserBodyBytes = 8 << 20
)

// Options configure one Web UI server. It never stops on its own: it runs
// until its context ends (Ctrl-C) or an explicit stop.
type Options struct {
	HeartbeatInterval time.Duration
	// TabLease bounds streams whose browser page can no longer renew them.
	TabLease time.Duration
	// AfterFunc is the deterministic deadline seam used by tab leases.
	AfterFunc TabLeaseAfterFunc
	// ActivityInterval paces the use pulses sent while a tab is connected.
	ActivityInterval time.Duration
	ShutdownTimeout  time.Duration
	Entropy          io.Reader
	OpenBrowser      func(context.Context, string) error
	// Wake starts the on-demand project server when a human using the Web UI
	// finds it stopped; nil never wakes it.
	Wake func(context.Context) error
	// Output receives the address, pairing code and notices; nil discards
	// them. Terminal says Output is a terminal: one status line is updated in
	// place rather than printing a line per change.
	Output   io.Writer
	Terminal bool
	// Listen is the HOST:PORT to bind for this run, without reading or changing
	// the saved default. Empty reuses the saved IPv4 loopback port, choosing
	// and saving an available port on first start. A wildcard host accepts any
	// host name on that port; any other address accepts only itself as the Host.
	Listen string
	// PublicURL is the address a path-based reverse proxy serves this Web UI
	// at. When set, its origin is the only accepted Host and Origin, and its
	// path is the prefix of every route; the listener stays as given.
	PublicURL string
	// Now and PairingWindow exist for tests; they default to the wall clock
	// and the fixed ten-minute window.
	Now           func() time.Time
	PairingWindow time.Duration
}

func (options *Options) defaults() {
	if options.HeartbeatInterval <= 0 {
		options.HeartbeatInterval = 30 * time.Second
	}
	if options.TabLease <= 0 {
		options.TabLease = 180 * time.Second
	}
	if options.AfterFunc == nil {
		options.AfterFunc = func(delay time.Duration, callback func()) TabLeaseTimer { return time.AfterFunc(delay, callback) }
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
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.PairingWindow <= 0 {
		options.PairingWindow = pairingWindow
	}
}

// publicURL is a validated --public-url: the scheme, the authority with an
// explicit port, and the path prefix ending in "/".
type publicURL struct {
	scheme, authority, prefix, text string
}

// parsePublicURL accepts an absolute HTTP(S) URL with a host and a canonical
// path prefix ending in "/". Userinfo, query, fragment, encoded characters
// and dot segments are refused rather than interpreted.
func parsePublicURL(raw string) (publicURL, error) {
	invalid := fmt.Errorf("--public-url %q must be an http(s) URL with a host and a path ending in /, without userinfo, query, fragment, encoded characters or dot segments", raw)
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil ||
		parsed.Opaque != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.ContainsAny(raw, "#%\\") ||
		parsed.RawPath != "" || !strings.HasSuffix(parsed.Path, "/") || strings.Contains(parsed.Path, "//") ||
		(parsed.Path != "/" && path.Clean(parsed.Path)+"/" != parsed.Path) || strings.HasSuffix(parsed.Host, ":") {
		return publicURL{}, invalid
	}
	defaultPort := "80"
	if parsed.Scheme == "https" {
		defaultPort = "443"
	}
	authority := normalAuthorityFor(parsed.Host, defaultPort)
	if host, _, err := net.SplitHostPort(authority); err != nil || host == "" {
		return publicURL{}, invalid
	}
	return publicURL{scheme: parsed.Scheme, authority: authority, prefix: parsed.Path, text: parsed.Scheme + "://" + parsed.Host + parsed.Path}, nil
}

type launcher struct {
	bootstrap ClientBootstrap
	options   Options
	core      *coreClient

	server   *http.Server
	listener net.Listener
	host     string // host:port of the direct address
	listen   string // the bound address as the listener reports it
	port     string
	anyHost  bool
	loopback bool
	aliases  map[string]bool
	// public is set for --public-url; entryPath is P and authenticatedPath A.
	public            *publicURL
	entryPath         string
	authenticatedPath string
	publicAddress     string
	cookieName        string
	secureCookie      bool
	releaseLock       func()
	releaseOnce       sync.Once

	mu             sync.Mutex
	configMu       sync.Mutex
	liveTabs       int
	activityCancel context.CancelFunc
	tabConnected   chan struct{}
	stopping       bool
	stopOnce       sync.Once
	stop           chan struct{}
	// stopped ends with stop; proxied core requests (notably the browser's
	// event stream) are bound to it so shutdown does not wait them out.
	stopped    context.Context
	stopCancel context.CancelFunc
	tabLeases  map[string]*tabLease

	// authMu guards browser trust: the cached trust document, this run's
	// activations and their CSRF tokens, use times, the request registry and
	// pairing. No core request runs while it is held.
	authMu    sync.Mutex
	trust     trustDocument
	activated map[string]string
	lastUsed  map[string]time.Time
	registry  map[string]map[*registration]bool
	pairing   pairingState
	realClock bool

	output      io.Writer
	outputMu    sync.Mutex
	statusShown bool
	statusEnded bool
	lastStatus  string
}

func newLauncher(bootstrap ClientBootstrap, options Options) (*launcher, error) {
	realClock := options.Now == nil
	options.defaults()
	var public *publicURL
	if options.PublicURL != "" {
		parsed, err := parsePublicURL(options.PublicURL)
		if err != nil {
			return nil, err
		}
		public = &parsed
	}
	output := options.Output
	if output == nil {
		output = io.Discard
	}
	stopped, stopCancel := context.WithCancel(context.Background())
	return &launcher{
		bootstrap: bootstrap, options: options, core: newCoreClient(bootstrap.SocketPath, options.Wake, options.HeartbeatInterval), public: public,
		cookieName: browserCookieNamePrefix + bootstrap.ProjectID, secureCookie: public != nil && public.scheme == "https",
		stop: make(chan struct{}), tabConnected: make(chan struct{}, 1), stopped: stopped, stopCancel: stopCancel,
		tabLeases: map[string]*tabLease{},
		activated: map[string]string{}, lastUsed: map[string]time.Time{}, registry: map[string]map[*registration]bool{},
		realClock: realClock, output: output,
	}, nil
}

func randomToken(entropy io.Reader) (string, error) {
	buffer := make([]byte, randomTokenBytes)
	if _, err := io.ReadFull(entropy, buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// start takes the project's server lock before publishing an address or
// generating pairing state, then reads trust, binds and serves. A failure
// releases what it took.
func (launcher *launcher) start() (<-chan error, error) {
	release, err := acquireServerLock(*launcher.bootstrap.ConfigPath)
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	if err := launcher.loadTrust(); err != nil {
		return nil, err
	}
	listener, err := launcher.bind()
	if err != nil {
		return nil, err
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
	launcher.entryPath, launcher.publicAddress = "/", "http://"+launcher.host+"/"
	if launcher.public != nil {
		launcher.entryPath, launcher.publicAddress = launcher.public.prefix, launcher.public.text
	}
	launcher.authenticatedPath = launcher.entryPath + "c/" + launcher.trust.Namespace + "/"
	launcher.authMu.Lock()
	launcher.startPairingLocked(launcher.options.Now())
	launcher.authMu.Unlock()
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
	if launcher.realClock {
		go launcher.pairingLoop()
	}
	serveErrors := make(chan error, 1)
	go func() {
		err := launcher.server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErrors <- err
	}()
	launcher.releaseLock = release
	started = true
	return serveErrors, nil
}

// bind opens the listener: by default the saved port on exact IPv4
// loopback, otherwise exactly the address the user asked for. A port in use
// by anything else stays a bind error; no other address is chosen.
func (launcher *launcher) bind() (net.Listener, error) {
	if launcher.options.Listen == "" {
		return launcher.bindDefault()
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

// acceptsHost reports whether a request's Host names this server: the public
// authority behind a proxy, else the listener. The browser's Origin must
// then match (see sameOrigin).
func (launcher *launcher) acceptsHost(host string) bool {
	if launcher.public != nil {
		return normalAuthorityFor(host, launcher.publicDefaultPort()) == launcher.public.authority
	}
	normal := normalAuthority(host)
	if launcher.anyHost {
		_, port, err := net.SplitHostPort(normal)
		return err == nil && port == launcher.port
	}
	return launcher.aliases[normal]
}

func (launcher *launcher) publicDefaultPort() string {
	if launcher.public != nil && launcher.public.scheme == "https" {
		return "443"
	}
	return "80"
}

// normalAuthority puts an HTTP authority in the form browsers send: host
// names are case-insensitive and the default port 80 may be omitted, so it
// lowercases the host and makes the port explicit. Malformed input is
// returned unchanged and then matches nothing.
func normalAuthority(authority string) string { return normalAuthorityFor(authority, "80") }

func normalAuthorityFor(authority, defaultPort string) string {
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		if strings.Contains(authority, ":") && !strings.HasPrefix(authority, "[") {
			return authority
		}
		host, port = strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]"), defaultPort
	}
	if host == "" {
		return authority
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

// sameOrigin reports whether the request's Origin is this server's origin:
// the public origin behind a proxy, else this request's own Host over http.
// allowAbsent accepts a request without an Origin header.
func (launcher *launcher) sameOrigin(request *http.Request, allowAbsent bool) bool {
	value := request.Header.Get("Origin")
	if value == "" {
		return allowAbsent
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" {
		return false
	}
	if launcher.public != nil {
		return parsed.Scheme == launcher.public.scheme && normalAuthorityFor(parsed.Host, launcher.publicDefaultPort()) == launcher.public.authority
	}
	return parsed.Scheme == "http" && normalAuthority(parsed.Host) == normalAuthority(request.Host)
}

// ServeHTTP routes the ordinary entry P and the authenticated path A
// (P + "c/" + namespace + "/"). P serves only the entry shell and pairing; it
// never reveals A.
func (launcher *launcher) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setBrowserSecurityHeaders(writer.Header())
	if !launcher.acceptsHost(request.Host) {
		http.Error(writer, "This address isn't the one this Teamup Web UI serves. Open the address it printed when it started.", http.StatusMisdirectedRequest)
		return
	}
	requestPath := request.URL.Path
	if request.URL.RawPath != "" || !strings.HasPrefix(requestPath, launcher.entryPath) {
		http.NotFound(writer, request)
		return
	}
	if strings.HasPrefix(requestPath, launcher.authenticatedPath) {
		launcher.serveAuthenticated(writer, request, "/"+strings.TrimPrefix(requestPath, launcher.authenticatedPath))
		return
	}
	localPath := "/" + strings.TrimPrefix(requestPath, launcher.entryPath)
	query := request.URL.RawQuery == ""
	switch {
	case request.Method == http.MethodGet && localPath == "/" && query:
		launcher.serveAsset(writer, "assets/index.html", "text/html; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.js" && query:
		launcher.serveAsset(writer, "assets/app.js", "text/javascript; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.css" && query:
		launcher.serveAsset(writer, "assets/app.css", "text/css; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/entry" && query:
		writeBrowserJSON(writer, map[string]string{"project_id": launcher.bootstrap.ProjectID, "public_prefix": launcher.entryPath})
	case request.Method == http.MethodPost && localPath == "/pair" && query:
		launcher.pairBrowser(writer, request)
	default:
		http.NotFound(writer, request)
	}
}

func (launcher *launcher) serveAuthenticated(writer http.ResponseWriter, request *http.Request, localPath string) {
	query := request.URL.RawQuery == ""
	switch {
	case request.Method == http.MethodGet && localPath == "/" && query:
		launcher.serveAsset(writer, "assets/index.html", "text/html; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.js" && query:
		launcher.serveAsset(writer, "assets/app.js", "text/javascript; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/app.css" && query:
		launcher.serveAsset(writer, "assets/app.css", "text/css; charset=utf-8")
	case request.Method == http.MethodGet && localPath == "/browser-session" && query:
		launcher.browserSession(writer, request)
	case request.Method == http.MethodPost && localPath == "/browser-session:activate" && query:
		launcher.activateBrowser(writer, request)
	case request.Method == http.MethodPost && localPath == "/browser-session:alive" && query:
		launcher.browserSessionAlive(writer, request)
	case request.Method == http.MethodGet && localPath == "/trusted-clients" && query:
		launcher.serveTrustedClients(writer, request)
	case request.Method == http.MethodGet && localPath == "/pairing-code" && query:
		launcher.servePairingCode(writer, request)
	case strings.HasPrefix(localPath, "/trusted-clients/") && query:
		launcher.trustedClientRoute(writer, request, strings.TrimPrefix(localPath, "/trusted-clients/"))
	case (request.Method == http.MethodGet || request.Method == http.MethodPut) && localPath == "/sidebar-order" && query:
		launcher.serveSidebarOrder(writer, request)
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
		http.Error(writer, "This Teamup Web UI is missing part of its page. Reinstall Teamup, then open the project address again.", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", contentType)
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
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

var browserTabPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type tabStream struct{ cancel context.CancelFunc }

// TabLeaseTimer stops one scheduled tab deadline.
type TabLeaseTimer interface{ Stop() bool }

// TabLeaseAfterFunc schedules one tab deadline; tests inject a deterministic scheduler.
type TabLeaseAfterFunc func(time.Duration, func()) TabLeaseTimer

type tabLease struct {
	clientID   string
	identity   tabLoadKey
	ctx        context.Context
	cancel     context.CancelFunc
	room       map[*tabStream]bool
	timer      TabLeaseTimer
	generation uint64
}

func browserTab(request *http.Request) (string, bool) { return browserID(request, "tab") }
func browserID(request *http.Request, name string) (string, bool) {
	values := request.URL.Query()[name]
	if len(values) != 1 {
		return "", false
	}
	return values[0], browserTabPattern.MatchString(values[0])
}
func browserPair(request *http.Request) (string, string, bool) {
	tab, a := browserID(request, "tab")
	load, b := browserID(request, "load")
	return tab, load, a && b
}
func withoutTabQuery(values url.Values) url.Values {
	copy := make(url.Values, len(values))
	for name, entries := range values {
		if name != "tab" && name != "load" {
			copy[name] = append([]string(nil), entries...)
		}
	}
	return copy
}
func tabLeaseKey(clientID, tab, load string) string { return clientID + "\x00" + tab + "\x00" + load }
func (launcher *launcher) leaseLocked(clientID, tab, load string) *tabLease {
	key := tabLeaseKey(clientID, tab, load)
	lease := launcher.tabLeases[key]
	if lease == nil {
		ctx, cancel := context.WithCancel(context.Background())
		lease = &tabLease{clientID: clientID, identity: tabLoadKey{tab, load}, ctx: ctx, cancel: cancel, room: map[*tabStream]bool{}}
		if launcher.tabLeases == nil {
			launcher.tabLeases = map[string]*tabLease{}
		}
		launcher.tabLeases[key] = lease
		launcher.liveTabs++
		select {
		case launcher.tabConnected <- struct{}{}:
		default:
		}
	}
	launcher.resetTabDeadlineLocked(key, lease)
	return lease
}

// Multiple calls may share a connection. Admission never cancels another call:
// only the room determines replacement. Each call releases just its own entry.
func (launcher *launcher) claimTabStream(parent context.Context, clientID, tab, load string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	stream := &tabStream{cancel: cancel}
	key := tabLeaseKey(clientID, tab, load)
	launcher.mu.Lock()
	lease := launcher.leaseLocked(clientID, tab, load)
	lease.room[stream] = true
	launcher.mu.Unlock()
	return ctx, func() {
		cancel()
		launcher.mu.Lock()
		current := launcher.tabLeases[key]
		if current == lease {
			delete(current.room, stream)
			// Keep the lease until its existing deadline. A reconnect of this same
			// pair reuses its room connection rather than admitting a new session.
		}
		launcher.mu.Unlock()
	}
}
func (launcher *launcher) renewTab(clientID, tab, load string) {
	launcher.mu.Lock()
	launcher.leaseLocked(clientID, tab, load)
	launcher.mu.Unlock()
}

// Serialize admission with denyLocked (authMu, then mu). Authorization may
// precede reading a slow request body; a revoked grant must not recreate a
// lease or register a stream after revocation has removed its leases.
func (launcher *launcher) admitBrowserTab(grant *browserGrant, tab, load string, stream bool) (func(), bool) {
	launcher.authMu.Lock()
	defer launcher.authMu.Unlock()
	if _, active := launcher.activated[grant.clientID]; !active || grant.ctx.Err() != nil {
		return func() {}, false
	}
	if stream {
		var release func()
		grant.ctx, release = launcher.claimTabStream(grant.ctx, grant.clientID, tab, load)
		return release, true
	}
	launcher.renewTab(grant.clientID, tab, load)
	return func() {}, true
}

func (launcher *launcher) resetTabDeadlineLocked(key string, lease *tabLease) {
	lease.generation++
	generation := lease.generation
	if lease.timer != nil {
		lease.timer.Stop()
	}
	lease.timer = launcher.options.AfterFunc(launcher.options.TabLease, func() { launcher.expireTab(key, lease, generation) })
}

func (launcher *launcher) expireTab(key string, expected *tabLease, generation uint64) {
	launcher.mu.Lock()
	lease := launcher.tabLeases[key]
	if lease != expected || lease == nil || lease.generation != generation {
		launcher.mu.Unlock()
		return
	}
	delete(launcher.tabLeases, key)
	lease.cancel()
	if launcher.liveTabs > 0 {
		launcher.liveTabs--
	}
	launcher.mu.Unlock()
	for stream := range lease.room {
		stream.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), launcher.options.ShutdownTimeout)
	defer cancel()
	if err := launcher.core.closeTab(ctx, lease.clientID, lease.identity); err != nil {
		_, _ = fmt.Fprintln(launcherLog, "teamup-webui: close expired tab:", err)
	}
}
func (launcher *launcher) cancelTabLeases(clientID string) {
	var streams []*tabStream
	launcher.mu.Lock()
	for key, lease := range launcher.tabLeases {
		if clientID != "" && lease.clientID != clientID {
			continue
		}
		if lease.timer != nil {
			lease.timer.Stop()
		}
		lease.cancel()
		for stream := range lease.room {
			streams = append(streams, stream)
		}
		if launcher.liveTabs > 0 {
			launcher.liveTabs--
		}
		delete(launcher.tabLeases, key)
	}
	launcher.mu.Unlock()
	for _, stream := range streams {
		stream.cancel()
	}
}
func (launcher *launcher) closeClientTabs(clientID string) {
	ctx, cancel := context.WithTimeout(context.Background(), launcher.options.ShutdownTimeout)
	defer cancel()
	if err := launcher.core.closeClientTabs(ctx, clientID); err != nil {
		_, _ = fmt.Fprintln(launcherLog, "teamup-webui: close browser sessions:", err)
	}
}

func (launcher *launcher) browserSessionAlive(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, true, true)
	if !ok {
		return
	}
	defer grant.done()
	if !isJSON(request.Header.Get("Content-Type")) {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "The browser tab renewal is invalid.", nil)
		return
	}
	var document struct {
		Tab  string `json:"tab"`
		Load string `json:"load"`
	}
	if !decodeBrowserJSON(writer, request, &document) {
		return
	}
	if !browserTabPattern.MatchString(document.Tab) || !browserTabPattern.MatchString(document.Load) {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "The browser tab renewal is invalid.", nil)
		return
	}
	if _, admitted := launcher.admitBrowserTab(grant, document.Tab, document.Load, false); !admitted {
		writeConfigError(writer, http.StatusUnauthorized, "unauthenticated", "This browser is not trusted for this project. Pair it again from the project address.", nil)
		return
	}
	writeBrowserJSON(writer, map[string]int64{"renew_after_ms": (launcher.options.TabLease / 6).Milliseconds()})
}

func (launcher *launcher) proxyAPI(writer http.ResponseWriter, request *http.Request, localPath string) {
	write := request.Method != http.MethodGet && request.Method != http.MethodHead
	grant, ok := launcher.authorizeBrowser(writer, request, write, true)
	if !ok {
		return
	}
	defer grant.done()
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
	if isSSE && !launcher.sameOrigin(request, true) {
		http.Error(writer, "invalid event-stream origin", http.StatusForbidden)
		return
	}
	tab, load, valid := browserPair(request)
	if !valid {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "A valid browser tab and load are required.", nil)
		return
	}
	request.URL.RawQuery = withoutTabQuery(request.URL.Query()).Encode()
	grant.ctx = withBrowserConnection(grant.ctx, grant.clientID, tab, load)
	releaseTab, admitted := launcher.admitBrowserTab(grant, tab, load, isSSE)
	if !admitted {
		writeConfigError(writer, http.StatusUnauthorized, "unauthenticated", "This browser is not trusted for this project. Pair it again from the project address.", nil)
		return
	}
	defer releaseTab()
	// Multipart messages stream to core, which owns configured file/count
	// limits. Applying the JSON cap here would silently lower those limits.
	mediaType, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	streamedUpload := request.Method == http.MethodPost && (corePath == "/v1/messages" || corePath == "/v1/plugin-packages") && mediaType == "multipart/form-data"
	if !streamedUpload {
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
	// Buffer bounded ordinary bodies before sending: the room may refuse at
	// its auth check without reading them. Multipart uploads stay streamed.
	// Preserve a first-send read failure instead of turning a partial body into
	// a successful request; such a body cannot be replayed.
	var replay []byte
	replayable := body == nil
	if body != nil && !streamedUpload {
		var readErr error
		replay, readErr = io.ReadAll(body)
		// Hide GetBody inference: only our explicit 401 path may resend a write.
		body = struct{ io.Reader }{bytes.NewReader(replay)}
		replayable = readErr == nil
		if readErr != nil {
			body = io.MultiReader(body, proxyBodyError{readErr})
		}
	}
	// The grant's context ends with the request, the launcher and this
	// client's revocation, so a revoked client's streams close at once.
	upstreamContext, cancelUpstream := context.WithCancel(grant.ctx)
	defer cancelUpstream()
	var response *http.Response
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		response, err = launcher.core.authorizedRequest(upstreamContext, request.Method, upstreamPath, body, headers, intent)
		if err != nil || response.StatusCode != http.StatusUnauthorized {
			break
		}
		data, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr == nil && coreErrorCode(data) == "replaced" {
			response.Body = io.NopCloser(bytes.NewReader(data))
			break
		}
		if attempt == 1 || !replayable {
			writeConfigError(writer, http.StatusServiceUnavailable, "room_reconnecting", "The project room isn't answering this browser right now. Try again.", nil)
			return
		}
		if replay != nil {
			// Hide GetBody inference: only our explicit 401 path may resend a write.
			body = struct{ io.Reader }{bytes.NewReader(replay)}
		}
	}
	if err != nil {
		var tooOld *errRoomTooOld
		if errors.As(err, &tooOld) {
			// A room below this launcher's minimum: the page gets the sentence as
			// the message and the numbers only as details for its console.
			writer.Header().Set("X-Teamup-Proxy-Admission", "not-sent")
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]any{
				"code": "room_too_old", "message": tooOld.Error(),
				"details": map[string]int{"room_protocol": tooOld.Room, "min_room_protocol": tooOld.Minimum},
			}})
			return
		}
		var refusal *coreRefusal
		if errors.As(err, &refusal) {
			// The room's protocol refusal reaches the page as it was written, so the page can ask for a reload.
			writer.Header().Set("X-Teamup-Proxy-Admission", "not-sent")
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusConflict)
			_, _ = writer.Write(refusal.document)
			return
		}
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
		// The headers go out now: a quiet room sends no body until a live event, and EventSource opens on headers (W-6 A8).
		if flusher, ok := writer.(http.Flusher); ok {
			flusher.Flush()
		}
		copySSE(writer, response.Body)
		return
	}
	_, _ = io.Copy(writer, response.Body)
}

type proxyBodyError struct{ err error }

func (body proxyBodyError) Read([]byte) (int, error) { return 0, body.err }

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

func (launcher *launcher) tabLive() bool {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	return launcher.liveTabs > 0 && !launcher.stopping
}

// activityLoop posts a use while any tab lease is live, at once when a lease
// is taken and then every ActivityInterval, so the on-demand room stays awake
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
		launcher.mu.Lock()
		var leases []*tabLease
		if !launcher.stopping {
			for _, lease := range launcher.tabLeases {
				leases = append(leases, lease)
			}
		}
		launcher.mu.Unlock()
		for _, lease := range leases {
			identity := withBrowserConnection(lease.ctx, lease.clientID, lease.identity.Tab, lease.identity.Load)
			pulseContext, cancel := context.WithTimeout(identity, launcher.options.ActivityInterval+minimumIdleTimeout)
			stop := context.AfterFunc(ctx, cancel)
			if ctx.Err() != nil {
				cancel()
			}
			err := launcher.core.activity(pulseContext)
			stop()
			cancel()
			if err == nil {
				break
			}
		}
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
	launcher.cancelTabLeases("")
	launcher.mu.Lock()
	if launcher.activityCancel != nil {
		launcher.activityCancel()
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
	// Orderly shutdown records the latest use times; a crash may keep older
	// ones, which never extends an inactivity lifetime.
	// It happens once, before the server lock is released: afterwards
	// another server may own the trust store.
	var trustErr error
	launcher.releaseOnce.Do(func() {
		launcher.authMu.Lock()
		if len(launcher.lastUsed) > 0 {
			trustErr = launcher.trustTransaction(nil)
		}
		launcher.authMu.Unlock()
		if launcher.releaseLock != nil {
			launcher.releaseLock()
		}
	})
	return errors.Join(shutdownErr, closeErr, trustErr)
}

// passiveBrowserWrite reports the browser writes that are not a use: the
// mailbox acknowledgment (a drain finalizer) and human status. A manual
// status selection records activity separately; timers never wake the core.
func passiveBrowserWrite(method, route string) bool {
	if method == http.MethodPut && route == "/v1/session/human-status" {
		return true
	}
	return method == http.MethodPost && strings.HasPrefix(route, "/v1/members/") && strings.HasSuffix(route, "/inbox:seen") &&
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
		case "config":
			return false, len(segments) == 1
		case "diagnostics":
			return false, len(segments) == 2 && segments[1] == "storage"
		case "project":
			return false, len(segments) == 1
		// Decision: exact room-policy GET/PUT only, through existing browser checks.
		// Serves: human policy editing; evidence: public revisioned room endpoint.
		// Alternative: expose room/* (unneeded authority); cost: two allowlist entries.
		case "room":
			return false, len(segments) == 2 && segments[1] == "instructions"
		case "snapshot":
			return false, len(segments) == 1
		case "events":
			return len(segments) == 1, len(segments) == 1
		case "members":
			return false, len(segments) == 1 || len(segments) == 2 ||
				(len(segments) == 3 && (segments[2] == "inbox" || segments[2] == "unread" || segments[2] == "dismissal" || segments[2] == "question-batches"))
		case "hosts":
			return false, len(segments) == 1
		case "workers":
			// WORKERVIEW: read-only; the upstream client has no response timeout,
			// so the room's 10 s relay deadline can reach the browser (>= 12 s).
			if len(segments) == 3 && segments[1] != "" && segments[2] == "conversation" {
				return false, true
			}
			if len(segments) == 2 && segments[1] == "open-commands" {
				return false, true
			}
			return false, (len(segments) == 3 || len(segments) == 4) && segments[1] != "" && segments[2] == "commands" && (len(segments) == 3 || segments[3] != "")
		case "channels":
			return false, len(segments) == 1 || len(segments) == 2 ||
				(len(segments) == 3 && (segments[2] == "cohort" || segments[2] == "instructions"))
		case "messages":
			return false, len(segments) == 1 || len(segments) == 2 || messageReactionsRoute(segments)
		case "plugin-releases":
			return false, len(segments) == 1
		case "plugins", "attachments":
			return false, len(segments) == 1 || len(segments) == 2
		}
	}
	if method == http.MethodDelete {
		return false, len(segments) == 2 && (segments[0] == "attachments" || segments[0] == "plugin-packages") && segments[1] != "" || messageReactionsRoute(segments)
	}
	if method == http.MethodPatch {
		return false, len(segments) == 2 && (segments[0] == "members" || segments[0] == "channels")
	}
	if method == http.MethodPut {
		return false, (len(segments) == 2 && segments[0] == "room" && segments[1] == "instructions") ||
			(len(segments) == 2 && segments[0] == "config" && segments[1] == "settings") ||
			// Only the session manager's section: the agents-after-restart setting (PAGEPOLISH S-4).
			(len(segments) == 3 && segments[0] == "config" && segments[1] == "plugins" && segments[2] == "teamup.session-manager") ||
			(len(segments) == 3 && segments[0] == "members" && segments[2] == "profile") ||
			(len(segments) == 3 && segments[0] == "channels" && (segments[2] == "cohort" || segments[2] == "instructions")) ||
			(len(segments) == 3 && segments[0] == "plugins" && segments[2] == "enablement")
	}
	if method == http.MethodPost {
		if route == "/v1/config:reload" || route == "/v1/plugin-releases:install" || route == "/v1/plugin-packages" {
			return false, true
		}
		if len(segments) == 1 && (segments[0] == "channels" || segments[0] == "messages" || segments[0] == "session:use" || segments[0] == "workers") {
			return false, true
		}
		if len(segments) == 3 && segments[0] == "workers" && segments[2] == "commands" {
			return false, true
		}
		if len(segments) == 3 && segments[0] == "hosts" && segments[1] != "" && segments[2] == "candidates:refresh" {
			return false, true
		}
		if messageReactionsRoute(segments) || questionBatchActionRoute(segments) {
			return false, true
		}
		if len(segments) == 3 && segments[0] == "members" && (segments[2] == "inbox:seen" || segments[2] == "inbox:seen-through") {
			return false, true
		}
		if len(segments) == 2 {
			resource, action, found := strings.Cut(segments[1], ":")
			if !found || resource == "" {
				return false, false
			}
			switch segments[0] {
			case "plugin-packages":
				return false, action == "install"
			case "members":
				return false, action == "dismiss" || action == "detach-current-session"
			case "channels":
				return false, action == "archive" || action == "delete"
			case "plugins":
				return false, action == "disable" || action == "run" || action == "remove" || action == "stop" || action == "restart"
			}
		}
	}
	return false, false
}
