package webui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Trusted browsers are remembered in the project's Web UI config, separate
// from pictures and the project name. The document is the authority: a
// cookie is valid only while its client's row and verifier remain.
const (
	trustedClientsFile    = "trusted-clients.json"
	trustDocumentVersion  = 2
	browserCookieMaxAge   = 34560000 // 400 days, the longest browsers keep
	clientIDPrefix        = "wcl_"
	clientCredentialBytes = 32
)

var (
	clientIDPattern  = regexp.MustCompile(`^wcl_[0-9a-f]{32}$`)
	namespacePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	digestPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errServerRunning = errors.New("Web UI already running for this project")
)

// trustDocument is version 2. DefaultExpireAfterDays is only the value a newly
// paired browser copies; each client carries its own ExpireAfterDays (null is
// Never).
type trustDocument struct {
	Version                int             `json:"version"`
	ProjectID              string          `json:"project_id"`
	Revision               int64           `json:"revision"`
	Namespace              string          `json:"namespace"`
	DefaultExpireAfterDays *int64          `json:"default_expire_after_days"`
	Clients                []trustedClient `json:"clients"`
}

type trustedClient struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	CredentialSHA256 string    `json:"credential_sha256"`
	CreatedAt        time.Time `json:"created_at"`
	LastActivatedAt  time.Time `json:"last_activated_at"`
	LastUsedAt       time.Time `json:"last_used_at"`
	ExpireAfterDays  *int64    `json:"expire_after_days"`
}

// trustDocumentV1 is the earlier document, with one inactivity setting for
// every browser. It is read only to be converted.
type trustDocumentV1 struct {
	Version        int               `json:"version"`
	ProjectID      string            `json:"project_id"`
	Revision       int64             `json:"revision"`
	Namespace      string            `json:"namespace"`
	InactivityDays *int64            `json:"inactivity_days"`
	Clients        []trustedClientV1 `json:"clients"`
}

type trustedClientV1 struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	CredentialSHA256 string    `json:"credential_sha256"`
	CreatedAt        time.Time `json:"created_at"`
	LastActivatedAt  time.Time `json:"last_activated_at"`
	LastUsedAt       time.Time `json:"last_used_at"`
}

// publicClient is a trusted client as browsers see it: never its verifier.
// ExpiresAt is the last activation plus ExpireAfterDays, or null for Never and
// for a duration too long to represent.
type publicClient struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	CreatedAt       time.Time  `json:"created_at"`
	LastActivatedAt time.Time  `json:"last_activated_at"`
	LastUsedAt      time.Time  `json:"last_used_at"`
	State           string     `json:"state"`
	ExpireAfterDays *int64     `json:"expire_after_days"`
	ExpiresAt       *time.Time `json:"expires_at"`
}

type trustedClientsView struct {
	Revision               int64          `json:"revision"`
	DefaultExpireAfterDays *int64         `json:"default_expire_after_days"`
	CurrentClientID        string         `json:"current_client_id"`
	Clients                []publicClient `json:"clients"`
}

func (launcher *launcher) trustPath() string {
	return filepath.Join(launcher.bootstrap.DataPath, trustedClientsFile)
}

// readTrust strictly reads the trust document. A missing file reports
// version 0; any other unreadable, malformed or foreign document is an error
// that leaves the file untouched.
func readTrust(path, projectID string) (trustDocument, error) {
	document, _, err := readTrustConverting(path, projectID)
	return document, err
}

// readTrustConverting is readTrust that also reports whether the file held
// the earlier version and was converted in memory: every browser and the
// default take that version's one inactivity setting. The caller writes the
// result back as version 2.
func readTrustConverting(path, projectID string) (trustDocument, bool, error) {
	var probe struct {
		Version int `json:"version"`
	}
	if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &probe) == nil && probe.Version == 1 {
		var earlier trustDocumentV1
		if err := readConfigDocument(path, "trusted browser list", &earlier, func() bool { return validTrustV1(earlier, projectID) }); err != nil {
			return trustDocument{}, false, err
		}
		return convertTrustV1(earlier), true, nil
	}
	var document trustDocument
	err := readConfigDocument(path, "trusted browser list", &document, func() bool { return validTrust(document, projectID) })
	return document, false, err
}

func convertTrustV1(earlier trustDocumentV1) trustDocument {
	document := trustDocument{Version: trustDocumentVersion, ProjectID: earlier.ProjectID, Revision: earlier.Revision,
		Namespace: earlier.Namespace, DefaultExpireAfterDays: copyDays(earlier.InactivityDays), Clients: make([]trustedClient, 0, len(earlier.Clients))}
	for _, client := range earlier.Clients {
		document.Clients = append(document.Clients, trustedClient{ID: client.ID, Name: client.Name, CredentialSHA256: client.CredentialSHA256,
			CreatedAt: client.CreatedAt, LastActivatedAt: client.LastActivatedAt, LastUsedAt: client.LastUsedAt, ExpireAfterDays: copyDays(earlier.InactivityDays)})
	}
	return document
}

func copyDays(days *int64) *int64 {
	if days == nil {
		return nil
	}
	copied := *days
	return &copied
}

func validDays(days *int64) bool { return days == nil || *days >= 1 }

func validTrust(document trustDocument, projectID string) bool {
	if document.Version != trustDocumentVersion || document.ProjectID != projectID || document.Revision < 0 ||
		!namespacePattern.MatchString(document.Namespace) || !validDays(document.DefaultExpireAfterDays) {
		return false
	}
	clients := make([]trustedClientV1, 0, len(document.Clients))
	for _, client := range document.Clients {
		if !validDays(client.ExpireAfterDays) {
			return false
		}
		clients = append(clients, trustedClientV1{ID: client.ID, Name: client.Name, CredentialSHA256: client.CredentialSHA256,
			CreatedAt: client.CreatedAt, LastActivatedAt: client.LastActivatedAt, LastUsedAt: client.LastUsedAt})
	}
	return validTrustClients(clients)
}

func validTrustV1(document trustDocumentV1, projectID string) bool {
	return document.Version == 1 && document.ProjectID == projectID && document.Revision >= 0 &&
		namespacePattern.MatchString(document.Namespace) && validDays(document.InactivityDays) && validTrustClients(document.Clients)
}

func validTrustClients(clients []trustedClientV1) bool {
	seen := make(map[string]bool, len(clients))
	for _, client := range clients {
		name := client.Name
		normal, ok := normalizedAlias(&name)
		if !clientIDPattern.MatchString(client.ID) || seen[client.ID] || !ok || *normal != client.Name ||
			!digestPattern.MatchString(client.CredentialSHA256) || client.CreatedAt.IsZero() ||
			client.LastActivatedAt.IsZero() || client.LastUsedAt.IsZero() {
			return false
		}
		seen[client.ID] = true
	}
	return true
}

// loadTrust reads the trust document at startup, creating it with a new
// namespace when missing. It never resets an unreadable document.
func (launcher *launcher) loadTrust() error {
	launcher.authMu.Lock()
	defer launcher.authMu.Unlock()
	unlock, err := launcher.lockConfig()
	if err != nil {
		return err
	}
	defer unlock()
	document, converted, err := readTrustConverting(launcher.trustPath(), launcher.bootstrap.ProjectID)
	if err != nil {
		return err
	}
	if converted {
		// The same atomic write every trust change uses; a failure leaves the
		// earlier file in place and stops the start.
		if err := writeConfigDocument(launcher.trustPath(), document); err != nil {
			return fmt.Errorf("cannot save %s: %w", launcher.trustPath(), err)
		}
	}
	if document.Version == 0 {
		namespace, err := randomToken(launcher.options.Entropy)
		if err != nil {
			return fmt.Errorf("create browser path namespace: %w", err)
		}
		document = trustDocument{Version: trustDocumentVersion, ProjectID: launcher.bootstrap.ProjectID, Namespace: namespace, Clients: []trustedClient{}}
		if err := writeConfigDocument(launcher.trustPath(), document); err != nil {
			return fmt.Errorf("cannot save %s: %w", launcher.trustPath(), err)
		}
	}
	launcher.trust = document
	return nil
}

// trustTransaction reads the current document under the config lock, folds in
// the in-memory use times, applies change and atomically writes the result.
// The caller holds authMu; no core request runs inside. A failed write
// changes neither the file nor the in-memory trust.
func (launcher *launcher) trustTransaction(change func(*trustDocument) error) error {
	unlock, err := launcher.lockConfig()
	if err != nil {
		return err
	}
	defer unlock()
	document, err := readTrust(launcher.trustPath(), launcher.bootstrap.ProjectID)
	if err != nil {
		return err
	}
	if document.Version == 0 || document.Namespace != launcher.trust.Namespace {
		return fmt.Errorf("%s changed outside this Web UI; restart it", launcher.trustPath())
	}
	for index := range document.Clients {
		if used := launcher.lastUsed[document.Clients[index].ID]; used.After(document.Clients[index].LastUsedAt) {
			document.Clients[index].LastUsedAt = used
		}
	}
	if change != nil {
		if err := change(&document); err != nil {
			return err
		}
	}
	if err := writeConfigDocument(launcher.trustPath(), document); err != nil {
		return fmt.Errorf("cannot save %s: %w", launcher.trustPath(), err)
	}
	launcher.trust = document
	return nil
}

func (launcher *launcher) trustedClientLocked(id string) (trustedClient, int) {
	for index, client := range launcher.trust.Clients {
		if client.ID == id {
			return client, index
		}
	}
	return trustedClient{}, -1
}

func (launcher *launcher) trustedClientsViewLocked(current string) trustedClientsView {
	view := trustedClientsView{Revision: launcher.trust.Revision, DefaultExpireAfterDays: launcher.trust.DefaultExpireAfterDays,
		CurrentClientID: current, Clients: make([]publicClient, 0, len(launcher.trust.Clients))}
	for _, client := range launcher.trust.Clients {
		view.Clients = append(view.Clients, launcher.publicClientLocked(client))
	}
	return view
}

func (launcher *launcher) publicClientLocked(client trustedClient) publicClient {
	used := client.LastUsedAt
	if memory := launcher.lastUsed[client.ID]; memory.After(used) {
		used = memory
	}
	return publicClient{ID: client.ID, Name: client.Name, CreatedAt: client.CreatedAt,
		LastActivatedAt: client.LastActivatedAt, LastUsedAt: used, State: "active",
		ExpireAfterDays: client.ExpireAfterDays, ExpiresAt: expiresAt(client.LastActivatedAt, client.ExpireAfterDays)}
}

// expiresAt is when a client's expiry is reached: its last activation plus
// whole days. It is null for Never and for a duration too long to represent
// (the same bound stale uses).
func expiresAt(lastActivated time.Time, days *int64) *time.Time {
	if days == nil || *days > math.MaxInt64/int64(24*time.Hour) {
		return nil
	}
	at := lastActivated.Add(time.Duration(*days) * 24 * time.Hour).UTC()
	return &at
}

func credentialDigest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// stale reports whether a client's last committed activation is at least its
// own expiry duration ago. Whole days, checked: a duration too long to
// represent is never reached.
func stale(lastActivated, now time.Time, days *int64) bool {
	if days == nil {
		return false
	}
	if *days > math.MaxInt64/int64(24*time.Hour) {
		return false
	}
	return now.Sub(lastActivated) >= time.Duration(*days)*24*time.Hour
}

// browserCookieValue reads the project's one browser cookie, "<id>.<credential>".
func (launcher *launcher) browserCookieValue(request *http.Request) (string, string, bool) {
	var value string
	count := 0
	for _, cookie := range request.Cookies() {
		if cookie.Name == launcher.cookieName {
			value = cookie.Value
			count++
		}
	}
	id, credential, found := strings.Cut(value, ".")
	if count != 1 || !found || !clientIDPattern.MatchString(id) || credential == "" {
		return "", "", false
	}
	return id, credential, true
}

func (launcher *launcher) setBrowserCookie(writer http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(writer, &http.Cookie{
		Name: launcher.cookieName, Value: value, Path: launcher.authenticatedPath, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: launcher.secureCookie,
	})
}

// browserGrant is one authorized browser request, registered with its client
// so revocation can cancel it. Its context ends with the request, at
// revocation and at launcher stop.
type browserGrant struct {
	clientID string
	ctx      context.Context
	done     func()
	entry    *registration
}

type registration struct{ cancel context.CancelFunc }

// authorizeBrowser checks the request's client: a trusted cookie, activation
// in this run unless activated is false, and for a write the exact origin and
// the client's CSRF token. It writes the refusal itself.
func (launcher *launcher) authorizeBrowser(writer http.ResponseWriter, request *http.Request, write, activated bool) (*browserGrant, bool) {
	id, credential, ok := launcher.browserCookieValue(request)
	if write && (!launcher.sameOrigin(request, false)) {
		writeConfigError(writer, http.StatusForbidden, "forbidden", "This request did not come from this Web UI.", nil)
		return nil, false
	}
	launcher.authMu.Lock()
	defer launcher.authMu.Unlock()
	client, index := launcher.trustedClientLocked(id)
	if !ok || launcher.stopped.Err() != nil || index < 0 || !sameToken(credentialDigest(credential), client.CredentialSHA256) {
		writeConfigError(writer, http.StatusUnauthorized, "unauthenticated", "This browser is not trusted for this project. Pair it again from the project address.", nil)
		return nil, false
	}
	token, active := launcher.activated[id]
	if activated && !active {
		writeConfigError(writer, http.StatusUnauthorized, "activation_required", "Open the project page in this browser again.", nil)
		return nil, false
	}
	if write && activated && !sameToken(request.Header.Get("X-Teamup-CSRF"), token) {
		writeConfigError(writer, http.StatusForbidden, "forbidden", "This request did not come from this Web UI.", nil)
		return nil, false
	}
	ctx, cancel := context.WithCancel(request.Context())
	stopWatch := context.AfterFunc(launcher.stopped, cancel)
	entry := &registration{cancel: cancel}
	if launcher.registry[id] == nil {
		launcher.registry[id] = make(map[*registration]bool)
	}
	launcher.registry[id][entry] = true
	if activated {
		launcher.lastUsed[id] = launcher.options.Now()
	}
	return &browserGrant{clientID: id, ctx: ctx, entry: entry, done: func() {
		stopWatch()
		cancel()
		launcher.authMu.Lock()
		delete(launcher.registry[id], entry)
		if len(launcher.registry[id]) == 0 {
			delete(launcher.registry, id)
		}
		launcher.authMu.Unlock()
	}}, true
}

// denyLocked makes a removed client's cookie worthless in this run and ends
// its other requests and streams. The caller has already deleted its row.
func (launcher *launcher) denyLocked(id string, except *browserGrant) {
	delete(launcher.activated, id)
	delete(launcher.lastUsed, id)
	launcher.cancelTabLeases(id)
	for entry := range launcher.registry[id] {
		// A self-revocation keeps its own request open to write the receipt.
		if except == nil || except.entry != entry {
			entry.cancel()
		}
	}
}

// browserSession is the passive locator probe: it proves the cookie and says
// the page must activate. It renews nothing and makes no room request.
func (launcher *launcher) browserSession(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, false, false)
	if !ok {
		return
	}
	defer grant.done()
	writeBrowserJSON(writer, map[string]any{"project_id": launcher.bootstrap.ProjectID, "client_id": grant.clientID, "activation_required": true, "error_reports_dsn": launcher.errorReportsDSN})
}

// activateBrowser is the page's start or return to visible. It checks
// inactivity against the previous committed activation before recording this
// one; a stale client is removed and refused.
func (launcher *launcher) activateBrowser(writer http.ResponseWriter, request *http.Request) {
	if !launcher.sameOrigin(request, false) || !isJSON(request.Header.Get("Content-Type")) {
		writeConfigError(writer, http.StatusForbidden, "forbidden", "This request did not come from this Web UI.", nil)
		return
	}
	var document struct{}
	if !decodeBrowserJSON(writer, request, &document) {
		return
	}
	id, credential, ok := launcher.browserCookieValue(request)
	launcher.authMu.Lock()
	client, index := launcher.trustedClientLocked(id)
	if !ok || launcher.stopped.Err() != nil || index < 0 || !sameToken(credentialDigest(credential), client.CredentialSHA256) {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusUnauthorized, "unauthenticated", "This browser is not trusted for this project. Pair it again from the project address.", nil)
		return
	}
	now := launcher.options.Now()
	if stale(client.LastActivatedAt, now, client.ExpireAfterDays) {
		err := launcher.trustTransaction(func(document *trustDocument) error {
			document.Clients = removeClient(document.Clients, id)
			document.Revision++
			return nil
		})
		if err == nil {
			launcher.denyLocked(id, nil)
		}
		launcher.authMu.Unlock()
		if err != nil {
			writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved.", nil)
			return
		}
		launcher.closeClientTabs(id)
		launcher.setBrowserCookie(writer, "", -1)
		writeConfigError(writer, http.StatusUnauthorized, "expired", "This browser was unused too long and must be paired again.", nil)
		return
	}
	token, active := launcher.activated[id]
	if !active {
		var err error
		if token, err = randomToken(launcher.options.Entropy); err != nil {
			launcher.authMu.Unlock()
			writeConfigError(writer, http.StatusInternalServerError, "entropy_unavailable", "The browser session could not be started.", nil)
			return
		}
	}
	err := launcher.trustTransaction(func(document *trustDocument) error {
		for index := range document.Clients {
			if document.Clients[index].ID == id {
				document.Clients[index].LastActivatedAt = now
				if now.After(document.Clients[index].LastUsedAt) {
					document.Clients[index].LastUsedAt = now
				}
				return nil
			}
		}
		return errors.New("trusted browser removed during activation")
	})
	if err != nil {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved.", nil)
		return
	}
	launcher.activated[id] = token
	launcher.authMu.Unlock()
	launcher.setBrowserCookie(writer, id+"."+credential, browserCookieMaxAge)
	writeBrowserJSON(writer, map[string]any{"project_id": launcher.bootstrap.ProjectID, "client_id": id, "csrf_token": token})
}

func removeClient(clients []trustedClient, id string) []trustedClient {
	kept := make([]trustedClient, 0, len(clients))
	for _, client := range clients {
		if client.ID != id {
			kept = append(kept, client)
		}
	}
	return kept
}

func (launcher *launcher) serveTrustedClients(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, false, true)
	if !ok {
		return
	}
	defer grant.done()
	launcher.authMu.Lock()
	view := launcher.trustedClientsViewLocked(grant.clientID)
	launcher.authMu.Unlock()
	writeBrowserJSON(writer, view)
}

// trustedClientRoute is PUT {id}, POST {id}:revoke or PUT policy below A.
func (launcher *launcher) trustedClientRoute(writer http.ResponseWriter, request *http.Request, rest string) {
	switch {
	case request.Method == http.MethodPut && rest == "policy":
		launcher.updatePolicy(writer, request)
	case request.Method == http.MethodPut && clientIDPattern.MatchString(rest):
		launcher.updateClient(writer, request, rest)
	case request.Method == http.MethodPost && strings.HasSuffix(rest, ":revoke") && clientIDPattern.MatchString(strings.TrimSuffix(rest, ":revoke")):
		launcher.revokeClient(writer, request, strings.TrimSuffix(rest, ":revoke"))
	default:
		http.NotFound(writer, request)
	}
}

// trustWrite authorizes a Settings write, decodes its JSON body and checks
// the expected revision, which is required. A stale revision changes nothing
// and answers 409 with the current safe view. On success it returns holding
// authMu.
func (launcher *launcher) trustWrite(writer http.ResponseWriter, request *http.Request, body any, expected func() *int64) (*browserGrant, bool) {
	grant, ok := launcher.authorizeBrowser(writer, request, true, true)
	if !ok {
		return nil, false
	}
	if !isJSON(request.Header.Get("Content-Type")) {
		grant.done()
		writeConfigError(writer, http.StatusUnsupportedMediaType, "invalid_request", "Send JSON.", nil)
		return nil, false
	}
	if !decodeBrowserJSON(writer, request, body) {
		grant.done()
		return nil, false
	}
	revision := expected()
	if revision == nil {
		grant.done()
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "expected_revision is required.", nil)
		return nil, false
	}
	launcher.authMu.Lock()
	if *revision != launcher.trust.Revision {
		view := launcher.trustedClientsViewLocked(grant.clientID)
		launcher.authMu.Unlock()
		grant.done()
		writeConfigError(writer, http.StatusConflict, "revision_conflict", "The trusted browsers changed elsewhere. Review them and try again.", view)
		return nil, false
	}
	return grant, true
}

// updateClient changes a browser's name, its expiry or both. At least one
// field is required; an expiry is an explicit null (Never) or a positive whole
// number of days.
func (launcher *launcher) updateClient(writer http.ResponseWriter, request *http.Request, id string) {
	var body struct {
		ExpectedRevision *int64          `json:"expected_revision"`
		Name             *string         `json:"name"`
		ExpireAfterDays  json.RawMessage `json:"expire_after_days"`
	}
	grant, ok := launcher.trustWrite(writer, request, &body, func() *int64 { return body.ExpectedRevision })
	if !ok {
		return
	}
	defer grant.done()
	if body.Name == nil && len(body.ExpireAfterDays) == 0 {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "Send a name, expire_after_days or both.", nil)
		return
	}
	var name *string
	if body.Name != nil {
		normal, valid := normalizedAlias(body.Name)
		if !valid {
			launcher.authMu.Unlock()
			writeConfigError(writer, http.StatusBadRequest, "invalid_request", "A browser name must contain 1–128 characters and no control characters.", nil)
			return
		}
		name = normal
	}
	var days *int64
	if len(body.ExpireAfterDays) != 0 {
		var valid bool
		if days, valid = inactivityDays(body.ExpireAfterDays); !valid {
			launcher.authMu.Unlock()
			writeConfigError(writer, http.StatusBadRequest, "invalid_request", "expire_after_days must be null or a positive whole number of days.", nil)
			return
		}
	}
	if _, index := launcher.trustedClientLocked(id); index < 0 {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusNotFound, "not_found", "That browser is not trusted.", nil)
		return
	}
	err := launcher.trustTransaction(func(document *trustDocument) error {
		for index := range document.Clients {
			if document.Clients[index].ID == id {
				if name != nil {
					document.Clients[index].Name = *name
				}
				if len(body.ExpireAfterDays) != 0 {
					document.Clients[index].ExpireAfterDays = copyDays(days)
				}
				document.Revision++
				return nil
			}
		}
		return errors.New("trusted browser not found")
	})
	if err != nil {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved.", nil)
		return
	}
	client, _ := launcher.trustedClientLocked(id)
	response := map[string]any{"client": launcher.publicClientLocked(client), "revision": launcher.trust.Revision}
	launcher.authMu.Unlock()
	writeBrowserJSON(writer, response)
}

// revokeClient deletes a client's row and verifier, refuses its cookie from
// now on and ends its other requests and streams. A self-revocation still
// answers if the connection allows, and clears the cookie.
func (launcher *launcher) revokeClient(writer http.ResponseWriter, request *http.Request, id string) {
	var body struct {
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	grant, ok := launcher.trustWrite(writer, request, &body, func() *int64 { return body.ExpectedRevision })
	if !ok {
		return
	}
	defer grant.done()
	if _, index := launcher.trustedClientLocked(id); index < 0 {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusNotFound, "not_found", "That browser is not trusted.", nil)
		return
	}
	err := launcher.trustTransaction(func(document *trustDocument) error {
		document.Clients = removeClient(document.Clients, id)
		document.Revision++
		return nil
	})
	if err != nil {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved.", nil)
		return
	}
	self := id == grant.clientID
	var except *browserGrant
	if self {
		except = grant
	}
	launcher.denyLocked(id, except)
	revision := launcher.trust.Revision
	launcher.authMu.Unlock()
	launcher.closeClientTabs(id)
	if self {
		launcher.setBrowserCookie(writer, "", -1)
	}
	writeBrowserJSON(writer, map[string]any{"client_id": id, "state": "revoked", "revision": revision})
}

func (launcher *launcher) updatePolicy(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		ExpectedRevision       *int64          `json:"expected_revision"`
		DefaultExpireAfterDays json.RawMessage `json:"default_expire_after_days"`
	}
	grant, ok := launcher.trustWrite(writer, request, &body, func() *int64 { return body.ExpectedRevision })
	if !ok {
		return
	}
	defer grant.done()
	days, valid := inactivityDays(body.DefaultExpireAfterDays)
	if !valid {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "default_expire_after_days must be null or a positive whole number of days.", nil)
		return
	}
	err := launcher.trustTransaction(func(document *trustDocument) error {
		document.DefaultExpireAfterDays = days
		document.Revision++
		return nil
	})
	if err != nil {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved.", nil)
		return
	}
	response := map[string]any{"default_expire_after_days": launcher.trust.DefaultExpireAfterDays, "revision": launcher.trust.Revision}
	launcher.authMu.Unlock()
	writeBrowserJSON(writer, response)
}

// inactivityDays accepts an explicit null (Never) or a positive whole number of days.
func inactivityDays(raw json.RawMessage) (*int64, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	if string(raw) == "null" {
		return nil, true
	}
	var days int64
	if json.Unmarshal(raw, &days) != nil || days < 1 {
		return nil, false
	}
	return &days, true
}

// decodeBrowserJSON strictly decodes one JSON object of at most
// maximumBrowserBodyBytes: unknown fields, trailing data and other values are
// refused, never cut. It writes the 400 itself.
func decodeBrowserJSON(writer http.ResponseWriter, request *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maximumBrowserBodyBytes))
	decoder.DisallowUnknownFields()
	var raw json.RawMessage
	if decoder.Decode(&raw) != nil || requireJSONEOF(decoder) != nil || len(raw) == 0 || raw[0] != '{' {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "Send one JSON object with only the documented fields.", nil)
		return false
	}
	strict := json.NewDecoder(strings.NewReader(string(raw)))
	strict.DisallowUnknownFields()
	if strict.Decode(target) != nil {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "Send one JSON object with only the documented fields.", nil)
		return false
	}
	return true
}

// normalizedAlias trims a browser name and checks it is 1–128 characters with
// no control characters. Decision: count Unicode code points, not encoded
// bytes. Serves: a readable Unicode browser label. Alternative: byte limits
// would shorten non-ASCII names; cost: character-count validation on writes.
func normalizedAlias(alias *string) (*string, bool) {
	if alias == nil {
		return nil, true
	}
	value := strings.TrimSpace(*alias)
	if length := utf8.RuneCountInString(value); length == 0 || length > 128 {
		return nil, false
	}
	if strings.ContainsFunc(value, unicode.IsControl) {
		return nil, false
	}
	return &value, true
}
