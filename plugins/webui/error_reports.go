package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// AT-400, AT-402: the page's opt-in error reports. POST /error-reports takes
// one Sentry envelope from a trusted browser and forwards it, unchanged, to the
// launcher's DSN: the Teamup developers' teamup-webui project. The launcher
// keeps nothing and never retries; the page drops anything but a 202.
const (
	maximumErrorReportBytes = 1 << 20
	errorReportsClientName  = "teamup-webui"
	// builtinErrorReportsDSN is a public client key by Sentry's design.
	builtinErrorReportsDSN = "https://775199e165fb30931102962d19882b73@o331217.ingest.us.sentry.io/4512522669129728"
	// errorReportsDSNVariable replaces the built-in DSN when the launcher
	// starts. It is a test seam, never shown on a screen.
	errorReportsDSNVariable = "TEAMUP_ERROR_REPORTS_DSN"
)

// errorReportsDSNFromEnvironment is the DSN a launcher started now reports to.
func errorReportsDSNFromEnvironment() string {
	if value := os.Getenv(errorReportsDSNVariable); value != "" {
		return value
	}
	return builtinErrorReportsDSN
}

// errorReportsTimeout bounds one forward to the project's ingest; a variable
// only so a test can shorten it.
var errorReportsTimeout = 10 * time.Second

// sentryTarget turns the launcher's DSN into the envelope URL and the
// key for Sentry's auth header.
func sentryTarget(dsn string) (endpoint, key string, ok bool) {
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Scheme != "https" || parsed.User == nil || parsed.User.Username() == "" || parsed.Host == "" {
		return "", "", false
	}
	project := strings.TrimPrefix(parsed.EscapedPath(), "/")
	if project == "" || strings.Trim(project, "0123456789") != "" {
		return "", "", false
	}
	return "https://" + parsed.Host + "/api/" + project + "/envelope/", parsed.User.Username(), true
}

// envelopeDSN returns the dsn of an envelope's header, the body's first line,
// and whether that line is a JSON object.
func envelopeDSN(body []byte) (dsn string, isEnvelope bool) {
	line, _, _ := bytes.Cut(body, []byte("\n"))
	var header map[string]json.RawMessage
	if json.Unmarshal(line, &header) != nil || header == nil {
		return "", false
	}
	_ = json.Unmarshal(header["dsn"], &dsn)
	return dsn, true
}

func errorReportsMediaTypeAllowed(header string) bool {
	mediaType, params, err := mime.ParseMediaType(header)
	if err != nil {
		return false
	}
	switch mediaType {
	case "application/x-sentry-envelope":
		return true
	case "text/plain":
		charset, has := params["charset"]
		return !has || strings.EqualFold(charset, "utf-8")
	}
	return false
}

// refuseErrorReport answers without a body and writes the one log line: the
// status and the reason, never the report.
func refuseErrorReport(writer http.ResponseWriter, status int, reason string) {
	_, _ = fmt.Fprintf(launcherLog, "teamup-webui: error report refused: %d %s\n", status, reason)
	writer.WriteHeader(status)
}

func (launcher *launcher) serveErrorReports(writer http.ResponseWriter, request *http.Request) {
	grant, ok := launcher.authorizeBrowser(writer, request, true, false)
	if !ok {
		return
	}
	defer grant.done()
	if !errorReportsMediaTypeAllowed(request.Header.Get("Content-Type")) {
		refuseErrorReport(writer, http.StatusBadRequest, "the content type is not an envelope's")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maximumErrorReportBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		refuseErrorReport(writer, http.StatusRequestEntityTooLarge, "the report is larger than 1 MiB")
		return
	}
	if err != nil {
		refuseErrorReport(writer, http.StatusBadRequest, "the report could not be read")
		return
	}
	dsn, isEnvelope := envelopeDSN(body)
	if !isEnvelope {
		refuseErrorReport(writer, http.StatusBadRequest, "the body is not an envelope")
		return
	}
	if dsn != launcher.errorReportsDSN {
		refuseErrorReport(writer, http.StatusForbidden, "the report names another address than the launcher's")
		return
	}
	endpoint, key, valid := sentryTarget(launcher.errorReportsDSN)
	if !valid {
		refuseErrorReport(writer, http.StatusBadGateway, "the launcher's address for reports is not usable")
		return
	}
	ctx, cancel := context.WithTimeout(grant.ctx, errorReportsTimeout)
	defer cancel()
	forward, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		refuseErrorReport(writer, http.StatusBadGateway, "the report could not be sent")
		return
	}
	forward.Header.Set("Content-Type", "application/x-sentry-envelope")
	forward.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_client="+errorReportsClientName+", sentry_key="+key)
	response, err := launcher.errorReportsClient().Do(forward)
	if err != nil {
		refuseErrorReport(writer, http.StatusBadGateway, "the report could not be sent: "+sentryFailure(err))
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		refuseErrorReport(writer, http.StatusBadGateway, fmt.Sprintf("the project refused the report with %d", response.StatusCode))
		return
	}
	writer.WriteHeader(http.StatusAccepted)
}

// sentryFailure names why a forward failed without quoting the address.
func sentryFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer within 10 seconds"
	case errors.Is(err, context.Canceled):
		return "the request ended"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return err.Error()
}

// errorReportsClient is the client that forwards reports: it never follows a
// redirect, so a report goes only to the address the room names.
func (launcher *launcher) errorReportsClient() *http.Client {
	if launcher.options.ErrorReportsTransport != nil {
		return &http.Client{Transport: launcher.options.ErrorReportsTransport, Timeout: errorReportsTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &http.Client{Timeout: errorReportsTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
