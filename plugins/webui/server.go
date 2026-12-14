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
	"net/netip"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/plugins/webserver"
)

// minimumIdleTimeout is the core's lowest allowed idle_timeout_ms (10 s). The
// launcher cannot read the configured value, so a connected tab pulses a use
// every third of this minimum, which keeps the room awake under any setting.
const minimumIdleTimeout = 10 * time.Second

const browserEventStreamRoute = "/v1/events"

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
	Output     io.Writer
	Terminal   bool
	Background bool // publish startup access notices for the calling command
	// Listen overrides the address and port for this run. A wildcard host
	// accepts any host name on that port.
	Listen string
	// PublicURL is the address a path-based reverse proxy serves this Web UI
	// at. When set, its origin is the only accepted Host and Origin, and its
	// path is the prefix of every route; the listener stays as given.
	PublicURL string
	// Now and PairingWindow exist for tests; they default to the wall clock
	// and the fixed ten-minute window.
	Now           func() time.Time
	PairingWindow time.Duration
	// ErrorReportsTransport carries forwarded error reports; nil uses the
	// default transport. Tests point it at a local fake ingest.
	ErrorReportsTransport http.RoundTripper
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
	settings  listenSettings

	server   *http.Server
	listener net.Listener
	listen   string // the bound address as the listener reports it
	port     string
	anyHost  bool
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
	// endedLoads are the loads of a tab whose lease a newer load ended; they
	// never take the tab again while the tab has a live lease.
	endedLoads map[string]map[string]struct{}
	// errorReportsDSN is read once, when the launcher starts.
	errorReportsDSN string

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

	startedAt        time.Time
	publishedPairing webserver.Pairing
	stopRequestDone  chan struct{}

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
	l := &launcher{
		bootstrap: bootstrap, options: options, settings: listenSettings{Host: "127.0.0.1"}, core: newCoreClient(bootstrap.SocketPath, options.Wake, options.HeartbeatInterval), public: public,
		cookieName: browserCookieNamePrefix + bootstrap.ProjectID, secureCookie: public != nil && public.scheme == "https",
		stop: make(chan struct{}), tabConnected: make(chan struct{}, 1), stopped: stopped, stopCancel: stopCancel,
		tabLeases: map[string]*tabLease{},
		activated: map[string]string{}, lastUsed: map[string]time.Time{}, registry: map[string]map[*registration]bool{},
		realClock: realClock, output: output, errorReportsDSN: errorReportsDSNFromEnvironment(),
	}
	l.core.loadEnded = l.loadEnded
	return l, nil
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
func (launcher *launcher) start(bind func() (net.Listener, error)) (<-chan error, error) {
	release, err := acquireServerLock(*launcher.bootstrap.ConfigPath, launcher.bootstrap.ProjectID)
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()
	if err := validateProjectAfterServerLock(launcher.bootstrap); err != nil {
		return nil, err
	}
	if err := launcher.removeServerStatus(); err != nil {
		return nil, err
	}
	if err := launcher.loadTrust(); err != nil {
		return nil, err
	}
	listener, err := bind()
	if err != nil {
		return nil, err
	}
	tcpAddress := listener.Addr().(*net.TCPAddr)
	launcher.listener = listener
	launcher.listen = listener.Addr().String()
	launcher.port = strconv.Itoa(tcpAddress.Port)
	launcher.aliases = map[string]bool{normalAuthority(launcher.listen): true}
	if tcpAddress.IP.IsUnspecified() {
		launcher.anyHost = true
	} else {
		requested := launcher.settings.Host
		if launcher.options.Listen != "" {
			requested, _, _ = net.SplitHostPort(launcher.options.Listen)
		}
		if requested != "" {
			launcher.aliases[normalAuthority(net.JoinHostPort(requested, launcher.port))] = true
		}
	}
	launcher.entryPath, launcher.publicAddress = "/", webserver.DirectAddress(launcher.listen)
	if launcher.public != nil {
		launcher.entryPath, launcher.publicAddress = launcher.public.prefix, launcher.public.text
	}
	launcher.authenticatedPath = launcher.entryPath + "c/" + launcher.trust.Namespace + "/"
	statusLock, err := webserver.AcquireStatusLock(context.Background(), launcher.bootstrap.DataPath)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	releaseServer := release
	release = func() {
		_ = statusLock.Release()
		releaseServer()
	}
	launcher.authMu.Lock()
	launcher.startedAt = launcher.options.Now().UTC()
	launcher.startPairingLocked(launcher.startedAt)
	if launcher.options.Background || launcher.public != nil {
		generation := webserver.Generation{PID: os.Getpid(), StartedAt: launcher.startedAt}
		explicit, scheme := launcher.accessOptions()
		if err := webserver.WriteStartupAccess(launcher.bootstrap.DataPath, generation, explicit, scheme); err != nil {
			launcher.authMu.Unlock()
			_ = listener.Close()
			return nil, fmt.Errorf("write Web UI access options: %w", err)
		}
	}
	err = launcher.publishServerStatusLocked()
	launcher.authMu.Unlock()
	if err != nil {
		_ = listener.Close()
		return nil, errors.Join(err, launcher.removeServerStatus())
	}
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
	launcher.stopRequestDone = make(chan struct{})
	go launcher.stopRequestLoop(webserver.Generation{PID: os.Getpid(), StartedAt: launcher.startedAt})
	started = true
	return serveErrors, nil
}

// bind opens the requested listener. An occupied port stays a bind error.
func (launcher *launcher) bind() (net.Listener, error) {
	network, address := "tcp", launcher.options.Listen
	if address == "" {
		host := launcher.settings.Host
		if host == "localhost" {
			host = "127.0.0.1"
		}
		network = "tcp4"
		if strings.Contains(host, ":") {
			network = "tcp6"
		}
		address = net.JoinHostPort(host, strconv.Itoa(int(launcher.settings.Port)))
	} else {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, fmt.Errorf("--listen %q must be HOST:PORT: %w", address, err)
		}
		ip, _ := netip.ParseAddr(host)
		ip = ip.WithZone("").Unmap()
		if ip.IsUnspecified() {
			network = "tcp6"
			if ip.Is4() {
				network = "tcp4"
			}
		}
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", address, err)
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
	case request.Method == http.MethodGet && browserCatalogs[localPath] && query:
		launcher.serveAsset(writer, "frontend/src"+localPath, "application/json")
	case request.Method == http.MethodGet && browserIcons[localPath] && query:
		launcher.serveAsset(writer, "assets"+localPath, "image/png")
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
	case request.Method == http.MethodGet && browserCatalogs[localPath] && query:
		launcher.serveAsset(writer, "frontend/src"+localPath, "application/json")
	case request.Method == http.MethodGet && browserIcons[localPath] && query:
		launcher.serveAsset(writer, "assets"+localPath, "image/png")
	case request.Method == http.MethodGet && localPath == "/browser-session" && query:
		launcher.browserSession(writer, request)
	case request.Method == http.MethodPost && localPath == "/error-reports" && query:
		launcher.serveErrorReports(writer, request)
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
	// data: images are generated member avatars and the tab icon; message Markdown renders no images.
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'; worker-src 'none'")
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

// withoutRawTabQuery removes browser identity while preserving the encoding
// and order of all parameters forwarded to the room.
func withoutRawTabQuery(raw string) string {
	fields := strings.Split(raw, "&")
	fields = slices.DeleteFunc(fields, func(field string) bool {
		name, _, _ := strings.Cut(field, "=")
		decoded, err := url.QueryUnescape(name)
		return err == nil && (decoded == "tab" || decoded == "load")
	})
	return strings.Join(fields, "&")
}

func tabLeaseKey(clientID, tab, load string) string { return clientID + "\x00" + tab + "\x00" + load }
func tabOnlyKey(clientID, tab string) string        { return clientID + "\x00" + tab }

// leaseLocked takes or renews a lease. A new lease ends every other live lease
// of the same browser and tab at once; the caller finishes those with
// endDisplaced after releasing the lock.
func (launcher *launcher) leaseLocked(clientID, tab, load string) (*tabLease, []*tabLease) {
	key := tabLeaseKey(clientID, tab, load)
	lease := launcher.tabLeases[key]
	var displaced []*tabLease
	if lease == nil {
		for otherKey, other := range launcher.tabLeases {
			if other.clientID != clientID || other.identity.Tab != tab || other.identity.Load == load {
				continue
			}
			if other.timer != nil {
				other.timer.Stop()
			}
			other.cancel()
			delete(launcher.tabLeases, otherKey)
			if launcher.liveTabs > 0 {
				launcher.liveTabs--
			}
			if launcher.endedLoads == nil {
				launcher.endedLoads = map[string]map[string]struct{}{}
			}
			ended := launcher.endedLoads[tabOnlyKey(clientID, tab)]
			if ended == nil {
				ended = map[string]struct{}{}
				launcher.endedLoads[tabOnlyKey(clientID, tab)] = ended
			}
			ended[other.identity.Load] = struct{}{}
			displaced = append(displaced, other)
		}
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
	return lease, displaced
}

// writeTabRefusal answers a request the tab slot refused: 401 `replaced` for an
// older load a newer load ended (the page reports that another load took over, then stops; it must not
// start an activation episode, which would take the tab back), otherwise the
// browser is not trusted.
func (launcher *launcher) writeTabRefusal(writer http.ResponseWriter, clientID, tab, load string) {
	if launcher.loadEnded(clientID, tab, load) {
		writeTabReplaced(writer)
		return
	}
	writeConfigError(writer, http.StatusUnauthorized, "unauthenticated", "This browser is not trusted for this project. Pair it again from the project address.", nil)
}

func writeTabReplaced(writer http.ResponseWriter) {
	writeConfigError(writer, http.StatusUnauthorized, "replaced", "This tab was replaced by a newer one.", nil)
}

// loadEnded reports whether a newer load ended this load's lease.
func (launcher *launcher) loadEnded(clientID string, tab, load string) bool {
	launcher.mu.Lock()
	defer launcher.mu.Unlock()
	_, ended := launcher.endedLoads[tabOnlyKey(clientID, tab)][load]
	return ended
}

// forgetEndedLocked drops a tab's ended loads once the tab has no live lease.
func (launcher *launcher) forgetEndedLocked(clientID, tab string) {
	for _, lease := range launcher.tabLeases {
		if lease.clientID == clientID && lease.identity.Tab == tab {
			return
		}
	}
	delete(launcher.endedLoads, tabOnlyKey(clientID, tab))
}

// endDisplaced closes what a newer load's lease displaced: streams first, then
// the room connection, one log line each.
func (launcher *launcher) endDisplaced(displaced []*tabLease) {
	for _, lease := range displaced {
		for stream := range lease.room {
			stream.cancel()
		}
		logLeaseEnded(lease, "newer load")
		if launcher.core == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), launcher.options.ShutdownTimeout)
		if err := launcher.core.closeTab(ctx, lease.clientID, lease.identity); err != nil {
			_, _ = fmt.Fprintln(launcherLog, "teamup-webui: close replaced tab:", err)
		}
		cancel()
	}
}

func logLeaseEnded(lease *tabLease, why string) {
	_, _ = fmt.Fprintf(launcherLog, "teamup-webui: tab %s load %s: lease ended (%s)\n", lease.identity.Tab, lease.identity.Load, why)
}

// Multiple calls may share a connection. Admission never cancels another call:
// only the room determines replacement. Each call releases just its own entry.
// claimTabStreamD is claimTabStream without closing the displaced leases: the
// caller closes them after it released its locks (endDisplaced calls the room).
func (launcher *launcher) claimTabStreamD(parent context.Context, clientID, tab, load string) (context.Context, func(), []*tabLease) {
	ctx, cancel := context.WithCancel(parent)
	stream := &tabStream{cancel: cancel}
	key := tabLeaseKey(clientID, tab, load)
	launcher.mu.Lock()
	lease, displaced := launcher.leaseLocked(clientID, tab, load)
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
	}, displaced
}
func (launcher *launcher) renewTabD(clientID, tab, load string) []*tabLease {
	launcher.mu.Lock()
	_, displaced := launcher.leaseLocked(clientID, tab, load)
	launcher.mu.Unlock()
	return displaced
}

// Serialize admission with denyLocked (authMu, then mu). Authorization may
// precede reading a slow request body; a revoked grant must not recreate a
// lease or register a stream after revocation has removed its leases.
func (launcher *launcher) admitBrowserTab(grant *browserGrant, tab, load string, stream bool) (func(), bool) {
	release, admitted, displaced := launcher.admitBrowserTabD(grant, tab, load, stream)
	// Closing a displaced load's room connection is a room call: it runs after
	// authMu is released, so a slow room never stalls other tabs' admission.
	launcher.endDisplaced(displaced)
	return release, admitted
}

func (launcher *launcher) admitBrowserTabD(grant *browserGrant, tab, load string, stream bool) (func(), bool, []*tabLease) {
	launcher.authMu.Lock()
	defer launcher.authMu.Unlock()
	if _, active := launcher.activated[grant.clientID]; !active || grant.ctx.Err() != nil {
		return func() {}, false, nil
	}
	if launcher.loadEnded(grant.clientID, tab, load) {
		// A newer load of this tab holds the connection; this load's lease
		// has ended and never takes it back.
		return func() {}, false, nil
	}
	if stream {
		ctx, release, displaced := launcher.claimTabStreamD(grant.ctx, grant.clientID, tab, load)
		grant.ctx = ctx
		return release, true, displaced
	}
	return func() {}, true, launcher.renewTabD(grant.clientID, tab, load)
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
	launcher.forgetEndedLocked(lease.clientID, lease.identity.Tab)
	launcher.mu.Unlock()
	logLeaseEnded(lease, "expired")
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
	var ended []*tabLease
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
		ended = append(ended, lease)
	}
	for tabKey := range launcher.endedLoads {
		if clientID == "" || strings.HasPrefix(tabKey, clientID+"\x00") {
			delete(launcher.endedLoads, tabKey)
		}
	}
	launcher.mu.Unlock()
	why := "revoked"
	if clientID == "" {
		why = "stopped"
	}
	for _, lease := range ended {
		logLeaseEnded(lease, why)
	}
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
		launcher.writeTabRefusal(writer, grant.clientID, document.Tab, document.Load)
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
	if corePath == "/v1/messages:batch-get" {
		request.URL.RawQuery = withoutRawTabQuery(request.URL.RawQuery)
	} else {
		request.URL.RawQuery = withoutTabQuery(request.URL.Query()).Encode()
	}
	grant.ctx = withBrowserConnection(grant.ctx, grant.clientID, tab, load)
	releaseTab, admitted := launcher.admitBrowserTab(grant, tab, load, isSSE)
	if !admitted {
		launcher.writeTabRefusal(writer, grant.clientID, tab, load)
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
	for _, name := range []string{"Content-Type", "Idempotency-Key", "If-Match", "Last-Event-ID", "Range", "If-Range"} {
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
		if errors.Is(err, errLoadReplaced) {
			writeTabReplaced(writer)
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
		// The headers go out now: a quiet room sends no body until a live event, and EventSource opens on headers.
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
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Disposition", "ETag", "Last-Modified", "Retry-After", "Cache-Control", "X-Content-Type-Options", "Content-Range", "Accept-Ranges"} {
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
	var trustErr, statusErr error
	launcher.releaseOnce.Do(func() {
		if launcher.stopRequestDone != nil {
			<-launcher.stopRequestDone
		}
		launcher.authMu.Lock()
		if len(launcher.lastUsed) > 0 {
			trustErr = launcher.trustTransaction(nil)
		}
		if launcher.releaseLock != nil {
			launcher.startedAt = time.Time{}
			statusErr = launcher.removeServerStatus()
		}
		launcher.authMu.Unlock()
		if launcher.releaseLock != nil {
			launcher.releaseLock()
		}
	})
	return errors.Join(shutdownErr, closeErr, trustErr, statusErr)
}

// passiveBrowserWrite reports the browser writes that are not a use: the
// mailbox acknowledgment (a drain finalizer) and human status. A manual
// status selection records activity separately; timers never wake the core.
func passiveBrowserWrite(method, route string) bool {
	if method == http.MethodPut && route == "/v1/session/human-status" {
		return true
	}
	// The page's once-a-minute activity report feeds the room's automatic Away
	// check; it is not a use that wakes the core or extends trust.
	if method == http.MethodPost && route == "/v1/session/human-activity" {
		return true
	}
	return method == http.MethodPost && strings.HasPrefix(route, "/v1/members/") && strings.HasSuffix(route, "/inbox:seen") &&
		strings.Count(route, "/") == 4
}

func browserRouteAllowed(method, route, rawPath string) (bool, bool) {
	if rawPath != "" || !strings.HasPrefix(route, "/v1/") || path.Clean(route) != route || strings.Contains(route, "//") {
		return false, false
	}
	segments := strings.Split(strings.TrimPrefix(route, "/v1/"), "/")
	for _, rule := range browserRoutes {
		if rule.method != method || len(rule.segments) != len(segments) {
			continue
		}
		matched := true
		for i, pattern := range rule.segments {
			got := segments[i]
			switch {
			case pattern == "{}":
				matched = got != ""
			case strings.HasPrefix(pattern, "{}:"):
				name, verb, found := strings.Cut(got, ":")
				matched = found && name != "" && verb == strings.TrimPrefix(pattern, "{}:")
			default:
				matched = got == pattern
			}
			if !matched {
				break
			}
		}
		if matched {
			return method == http.MethodGet && route == browserEventStreamRoute, true
		}
	}
	return false, false
}
