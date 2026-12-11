package webui

import (
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Pairing turns a one-time code into a trusted browser. The policy is fixed
// by the owner: eight symbols, ten failed guesses per ten-minute window
// across every caller and code. Each code lives for ten minutes from issue;
// the failure windows advance independently. State lives only in this process.
const (
	pairingAlphabet    = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	pairingCodeLength  = 8
	pairingMaxFailures = 10
	pairingWindow      = 10 * time.Minute
)

type pairingState struct {
	windowStart   time.Time
	windowEnd     time.Time
	codeExpiresAt time.Time
	// code is "" when entropy failed; pairing is then unavailable until the
	// next code expiry, and an expired code is never reused.
	code     string
	failures int
}

// newPairingCode draws eight uniform symbols: the alphabet has 32 symbols,
// so the low five bits of each random byte select one without bias.
func newPairingCode(entropy io.Reader) (string, error) {
	buffer := make([]byte, pairingCodeLength)
	if _, err := io.ReadFull(entropy, buffer); err != nil {
		return "", err
	}
	code := make([]byte, pairingCodeLength)
	for index, value := range buffer {
		code[index] = pairingAlphabet[value&31]
	}
	return string(code), nil
}

// normalizePairingCode accepts ASCII lowercase and ignores ASCII spaces and
// hyphens, nothing else. ok is false when the result is not a well-formed code.
func normalizePairingCode(value string) (string, bool) {
	var code strings.Builder
	for index := 0; index < len(value); index++ {
		character := value[index]
		switch {
		case character == ' ' || character == '-':
			continue
		case character >= 'a' && character <= 'z':
			character -= 'a' - 'A'
		}
		code.WriteByte(character)
	}
	normal := code.String()
	if len(normal) != pairingCodeLength {
		return normal, false
	}
	for index := 0; index < len(normal); index++ {
		if !strings.ContainsRune(pairingAlphabet, rune(normal[index])) {
			return normal, false
		}
	}
	return normal, true
}

func displayPairingCode(code string) string {
	if len(code) != pairingCodeLength {
		return ""
	}
	return code[:4] + "-" + code[4:]
}

// startPairingLocked opens the first window at startup.
func (launcher *launcher) startPairingLocked(now time.Time) {
	launcher.pairing = pairingState{windowStart: now, windowEnd: now.Add(launcher.options.PairingWindow)}
	launcher.pairing.code, _ = newPairingCode(launcher.options.Entropy)
	launcher.pairing.codeExpiresAt = launcher.options.Now().Add(launcher.options.PairingWindow)
}

// advancePairingLocked independently advances the fixed failure window and
// renews an expired code. It reports whether either deadline was reached.
func (launcher *launcher) advancePairingLocked(now time.Time) bool {
	changed := false
	window := launcher.options.PairingWindow
	if !now.Before(launcher.pairing.windowEnd) {
		elapsed := now.Sub(launcher.pairing.windowStart) / window
		launcher.pairing.windowStart = launcher.pairing.windowStart.Add(elapsed * window)
		launcher.pairing.windowEnd = launcher.pairing.windowStart.Add(window)
		launcher.pairing.failures = 0
		changed = true
	}
	if !now.Before(launcher.pairing.codeExpiresAt) {
		launcher.pairing.code, _ = newPairingCode(launcher.options.Entropy)
		launcher.pairing.codeExpiresAt = launcher.options.Now().Add(window)
		changed = true
	}
	return changed
}

type pairingCodeView struct {
	Code      *string   `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
	ResetAt   time.Time `json:"reset_at"`
	// WindowMS is a code's lifetime and RemainingMS is time to its expiry
	// (until reset when locked), both computed when served so a browser can
	// count down without comparing clocks.
	WindowMS          int64 `json:"window_ms"`
	RemainingMS       int64 `json:"remaining_ms"`
	FailedAttempts    int   `json:"failed_attempts"`
	AttemptsRemaining int   `json:"attempts_remaining"`
	Locked            bool  `json:"locked"`
}

func (launcher *launcher) pairingViewLocked(now time.Time) pairingCodeView {
	state := launcher.pairing
	view := pairingCodeView{ExpiresAt: state.codeExpiresAt.UTC(), ResetAt: state.windowEnd.UTC(), FailedAttempts: state.failures,
		WindowMS: launcher.options.PairingWindow.Milliseconds(), RemainingMS: max(state.codeExpiresAt.Sub(now).Milliseconds(), 0),
		AttemptsRemaining: max(pairingMaxFailures-state.failures, 0), Locked: state.failures >= pairingMaxFailures}
	if view.Locked {
		view.RemainingMS = max(state.windowEnd.Sub(now).Milliseconds(), 0)
	}
	if !view.Locked && state.code != "" {
		code := displayPairingCode(state.code)
		view.Code = &code
	}
	return view
}

// servePairingCode shows the current code to an activated browser. Reading
// it issues nothing unless the current code has expired, and advances due windows.
func (launcher *launcher) servePairingCode(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, false, true)
	if !ok {
		return
	}
	defer grant.done()
	launcher.authMu.Lock()
	now := launcher.options.Now()
	moved := launcher.advancePairingLocked(now)
	view := launcher.pairingViewLocked(now)
	launcher.authMu.Unlock()
	if moved {
		launcher.printPairingStatus(true)
	}
	writeBrowserJSON(writer, view)
}

// pairBrowser trusts a new browser for the current code. In order, under the
// auth mutex: due windows and codes advance; an exhausted window refuses; a wrong
// code, including a malformed one, uses a guess; a match prepares the next
// code and the new client, commits the trust document, and only then
// consumes the code and answers with the locator and cookie. A failed write
// or entropy failure consumes nothing and trusts nothing.
func (launcher *launcher) pairBrowser(writer http.ResponseWriter, request *http.Request) {
	if !launcher.sameOrigin(request, false) || !isJSON(request.Header.Get("Content-Type")) {
		writeConfigError(writer, http.StatusForbidden, "forbidden", "This request did not come from this Web UI.", nil)
		return
	}
	var body struct {
		Name *string `json:"name"`
		Code *string `json:"code"`
	}
	if !decodeBrowserJSON(writer, request, &body) {
		return
	}
	name, nameValid := normalizedAlias(body.Name)
	if body.Name == nil || body.Code == nil || !nameValid {
		writeConfigError(writer, http.StatusBadRequest, "invalid_request", "Send a browser name of 1–128 characters and the pairing code.", nil)
		return
	}
	code, _ := normalizePairingCode(*body.Code)
	now := launcher.options.Now()

	launcher.authMu.Lock()
	moved := launcher.advancePairingLocked(now)
	state := launcher.pairing
	if launcher.stopped.Err() != nil {
		launcher.authMu.Unlock()
		writeConfigError(writer, http.StatusServiceUnavailable, "stopping", "The Web UI is stopping.", nil)
		return
	}
	if state.failures >= pairingMaxFailures {
		launcher.authMu.Unlock()
		if moved {
			launcher.printPairingStatus(true)
		}
		writePairingLocked(writer, state.windowEnd)
		return
	}
	if state.code == "" {
		// Entropy failed when issuing the code: there is no code to guess.
		launcher.authMu.Unlock()
		if moved {
			launcher.printPairingStatus(true)
		}
		writeConfigError(writer, http.StatusServiceUnavailable, "pairing_unavailable", "Pairing is unavailable until the next code. Try again later.", nil)
		return
	}
	if len(code) != len(state.code) || subtle.ConstantTimeCompare([]byte(code), []byte(state.code)) != 1 {
		launcher.pairing.failures++
		locked := launcher.pairing.failures >= pairingMaxFailures
		launcher.authMu.Unlock()
		if moved || locked {
			launcher.printPairingStatus(true)
		}
		writeConfigError(writer, http.StatusForbidden, "pairing_code_invalid", "That pairing code is not correct. Check the code the Web UI shows and try again.", nil)
		return
	}
	successor, codeErr := newPairingCode(launcher.options.Entropy)
	id, idErr := randomHex(launcher, 16)
	credential, credentialErr := randomToken(launcher.options.Entropy)
	if codeErr != nil || idErr != nil || credentialErr != nil {
		launcher.authMu.Unlock()
		if moved {
			launcher.printPairingStatus(true)
		}
		writeConfigError(writer, http.StatusInternalServerError, "pairing_unavailable", "Pairing is unavailable right now. Try again.", nil)
		return
	}
	client := trustedClient{ID: clientIDPrefix + id, Name: *name, CredentialSHA256: credentialDigest(credential),
		CreatedAt: now, LastActivatedAt: now, LastUsedAt: now}
	err := launcher.trustTransaction(func(document *trustDocument) error {
		// The browser copies the default as it stands now; later changes to
		// the default never reach it.
		client.ExpireAfterDays = copyDays(document.DefaultExpireAfterDays)
		document.Clients = append(document.Clients, client)
		document.Revision++
		return nil
	})
	if err != nil {
		launcher.authMu.Unlock()
		if moved {
			launcher.printPairingStatus(true)
		}
		writeConfigError(writer, http.StatusInternalServerError, "trust_unwritable", "The trusted browser list could not be saved; this browser was not paired.", nil)
		return
	}
	launcher.pairing.code = successor
	// The successor is issued only after trust persistence succeeds. Time
	// waiting for entropy or a concurrent config writer is not its lifetime.
	launcher.pairing.codeExpiresAt = launcher.options.Now().Add(launcher.options.PairingWindow)
	launcher.authMu.Unlock()
	launcher.printPairingStatus(true)
	launcher.setBrowserCookie(writer, client.ID+"."+credential, browserCookieMaxAge)
	writeBrowserJSON(writer, map[string]string{"client_id": client.ID, "authenticated_path": launcher.authenticatedPath})
}

func writePairingLocked(writer http.ResponseWriter, resetAt time.Time) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Retry-After", fmt.Sprint(max(int(time.Until(resetAt).Seconds()), 1)))
	writer.WriteHeader(http.StatusTooManyRequests)
	_, _ = fmt.Fprintf(writer, `{"error":{"code":"pairing_locked","message":"Too many wrong pairing codes. Pairing reopens at the reset time.","reset_at":%q}}`+"\n", resetAt.UTC().Format(time.RFC3339Nano))
}

func randomHex(launcher *launcher, size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := io.ReadFull(launcher.options.Entropy, buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

// pairingStatus is the terminal's one-line state: address and code, or
// lockout, or unavailability.
func (launcher *launcher) pairingStatus() string {
	launcher.authMu.Lock()
	state := launcher.pairing
	launcher.authMu.Unlock()
	switch {
	case state.failures >= pairingMaxFailures:
		return fmt.Sprintf("Teamup Web UI: %s · pairing locked until %s", launcher.publicAddress, state.windowEnd.Local().Format("15:04:05"))
	case state.code == "":
		return fmt.Sprintf("Teamup Web UI: %s · pairing unavailable until %s", launcher.publicAddress, state.codeExpiresAt.Local().Format("15:04:05"))
	default:
		return fmt.Sprintf("Teamup Web UI: %s · pairing code %s (until %s)", launcher.publicAddress, displayPairingCode(state.code), state.codeExpiresAt.Local().Format("15:04:05"))
	}
}

// printPairingStatus shows the status. A terminal keeps one updated line; a
// redirected output gets a plain line only when the code, lockout or window
// changed.
func (launcher *launcher) printPairingStatus(changed bool) {
	if changed {
		launcher.authMu.Lock()
		err := launcher.publishServerStatusLocked()
		launcher.authMu.Unlock()
		if err != nil {
			launcher.notice("%v", err)
		}
	}
	line := launcher.pairingStatus()
	launcher.outputMu.Lock()
	defer launcher.outputMu.Unlock()
	if launcher.statusEnded {
		return
	}
	if launcher.options.Terminal {
		_, _ = fmt.Fprintf(launcher.output, "\r\x1b[2K%s", line)
		launcher.statusShown = true
		return
	}
	if changed && line != launcher.lastStatus {
		_, _ = fmt.Fprintln(launcher.output, line)
	}
	launcher.lastStatus = line
}

// notice prints an ordinary launcher line, keeping a terminal's status line
// below it.
func (launcher *launcher) notice(format string, args ...any) {
	launcher.outputMu.Lock()
	if launcher.options.Terminal && launcher.statusShown {
		_, _ = fmt.Fprint(launcher.output, "\r\x1b[2K")
	}
	_, _ = fmt.Fprintf(launcher.output, format+"\n", args...)
	shown := launcher.options.Terminal && launcher.statusShown
	launcher.outputMu.Unlock()
	if shown {
		launcher.printPairingStatus(false)
	}
}

// endStatus clears a terminal's status line for the stopping messages and
// stops further status output.
func (launcher *launcher) endStatus() {
	launcher.outputMu.Lock()
	defer launcher.outputMu.Unlock()
	if launcher.options.Terminal && launcher.statusShown {
		_, _ = fmt.Fprint(launcher.output, "\r\x1b[2K")
	}
	launcher.statusShown, launcher.statusEnded = false, true
}

// pairingLoop wakes at either deadline, even with no trusted browser,
// and prints changes. It ends with stop.
func (launcher *launcher) pairingLoop() {
	for {
		launcher.authMu.Lock()
		deadline := launcher.pairing.windowEnd
		if launcher.pairing.codeExpiresAt.Before(deadline) {
			deadline = launcher.pairing.codeExpiresAt
		}
		wait := deadline.Sub(launcher.options.Now())
		launcher.authMu.Unlock()
		timer := time.NewTimer(max(wait, 0))
		select {
		case <-launcher.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		launcher.authMu.Lock()
		moved := launcher.advancePairingLocked(launcher.options.Now())
		launcher.authMu.Unlock()
		if moved {
			launcher.printPairingStatus(true)
		}
	}
}
