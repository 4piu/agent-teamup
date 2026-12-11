package packageacquire

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// Download fetches one explicit HTTPS artifact into project-local temporary
// storage. A caller-supplied digest is optional; the recorded digest is always
// computed from the exact downloaded bytes.
func Download(ctx context.Context, client *http.Client, source, stateDir, expected string) (path, digest string, cleanup func(), err error) {
	path, digest, _, cleanup, err = download(ctx, client, source, stateDir, expected, expected != "")
	return
}

func download(ctx context.Context, client *http.Client, source, stateDir, expected string, allowCrossHost bool) (path, digest, servedBy string, cleanup func(), err error) {
	cleanup = func() {}
	if err = ValidatePackageURL(source); err != nil {
		return
	}
	if expected != "" && !isDigest(expected) {
		err = errors.New("expected SHA-256 must be 64 lowercase hex characters")
		return
	}
	bounded := safeClient(client, 2*time.Minute, allowCrossHost)
	parsed, _ := url.Parse(source)
	parsed.Scheme = "https"
	request, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if reqErr != nil {
		err = reqErr
		return
	}
	request.Header.Set("User-Agent", "teamup-manager")
	response, reqErr := bounded.Do(request)
	if reqErr != nil {
		err = reqErr
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		err = fmt.Errorf("package download returned HTTP %d", response.StatusCode)
		return
	}
	if response.ContentLength > maxArchiveBytes {
		err = ErrKnownPackageTooLarge
		return
	}
	servedBy = response.Request.URL.Host
	file, createErr := project.CreatePrivateTemp(stateDir, ".download-")
	if createErr != nil {
		err = createErr
		return
	}
	path = file.Name()
	cleanup = func() { _ = os.Remove(path) }
	hash := sha256.New()
	count, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxArchiveBytes+1))
	err = copyErr
	if err == nil && count > maxArchiveBytes {
		err = errors.New("package download exceeds size limit in transit")
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return
	}
	digest = hex.EncodeToString(hash.Sum(nil))
	if expected != "" && digest != expected {
		err = fmt.Errorf("package SHA-256 mismatch: expected %s, got %s", expected, digest)
	}
	return
}

func validateURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || len(raw) > 2048 {
		return errors.New("package source must be a bounded HTTPS URL without credentials or fragment")
	}
	return nil
}

func safeClient(client *http.Client, timeout time.Duration, allowCrossHost bool) *http.Client {
	if client == nil {
		client = &http.Client{}
	}
	bounded := *client
	if bounded.Timeout == 0 {
		bounded.Timeout = timeout
	}
	bounded.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) > 5 {
			return errors.New("too many package redirects")
		}
		if !allowCrossHost && len(via) != 0 && request.URL.Host != via[0].URL.Host {
			return errors.New("package URL without expected checksum redirected to another host")
		}
		return validateURL(request.URL.String())
	}
	return &bounded
}

func isDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}
