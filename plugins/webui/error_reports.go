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
	"strings"
	"time"
)

// AT-400: the page's opt-in error reports. POST /error-reports takes one
// Sentry envelope from a trusted browser and forwards it, unchanged, to the
// project whose address the room holds in error_reports_address. The launcher
// keeps nothing and never retries; the page drops anything but a 202.
const (
	maximumErrorReportBytes = 1 << 20
	errorReportsSetting     = "error_reports_address"
	errorReportsClientName  = "teamup-webui"
)

// errorReportsTimeout bounds one forward to the project's ingest; a variable
// only so a test can shorten it.
var errorReportsTimeout = 10 * time.Second

// errorReportsAddress reads the room's current address for this browser's
// client through one of its live tabs' room connection, as a passive read.
func (launcher *launcher) errorReportsAddress(ctx context.Context, clientID string) (string, error) {
	launcher.mu.Lock()
	var lease *tabLease
	for _, candidate := range launcher.tabLeases {
		if candidate.clientID == clientID {
			lease = candidate
			break
		}
	}
	launcher.mu.Unlock()
	if lease == nil {
		return "", errors.New("this browser has no open page")
	}
	ctx = withBrowserConnection(ctx, clientID, lease.identity.Tab, lease.identity.Load)
	response, err := launcher.core.authorizedRequest(ctx, http.MethodGet, "/v1/config", nil, nil, intentPassive)
	if err != nil {
		return "", fmt.Errorf("the room did not answer: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maximumCoreResponseBytes+1))
	if err != nil || response.StatusCode != http.StatusOK || len(data) > maximumCoreResponseBytes {
		return "", fmt.Errorf("the room answered %s", response.Status)
	}
	var document struct {
		Entries []struct {
			Key     string `json:"key"`
			Running any    `json:"running"`
		} `json:"entries"`
	}
	if json.Unmarshal(data, &document) != nil {
		return "", errors.New("the room's configuration was unreadable")
	}
	for _, entry := range document.Entries {
		if entry.Key == errorReportsSetting {
			address, _ := entry.Running.(string)
			return address, nil
		}
	}
	return "", nil
}

// sentryTarget turns the room's validated DSN into the envelope URL and the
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
	address, err := launcher.errorReportsAddress(grant.ctx, grant.clientID)
	if err != nil {
		refuseErrorReport(writer, http.StatusBadGateway, "the room's address for reports could not be read: "+err.Error())
		return
	}
	if address == "" {
		refuseErrorReport(writer, http.StatusNotFound, "the room has no address for error reports")
		return
	}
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
	if dsn != address {
		refuseErrorReport(writer, http.StatusForbidden, "the report names another address than the room's")
		return
	}
	endpoint, key, valid := sentryTarget(address)
	if !valid {
		refuseErrorReport(writer, http.StatusBadGateway, "the room's address for reports is not usable")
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
