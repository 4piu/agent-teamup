package packageacquire

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// ErrKnownPackageTooLarge distinguishes a declared oversized download from an
// unknown length download that passes the bound in transit.
var ErrKnownPackageTooLarge = errors.New("package download exceeds size limit (Content-Length above 128 MiB)")

// ValidatePackageURL applies the explicit-address rules shared with the CLI.
func ValidatePackageURL(raw string) error {
	if err := validateURL(raw); err != nil {
		return err
	}
	if strings.ContainsAny(raw, "?#") {
		return errors.New("package address must not contain a query or fragment")
	}
	return nil
}

// DownloadForStaging follows HTTPS redirects across hosts and records the final
// serving host. The caller owns cleanup even when acquisition fails.
func DownloadForStaging(ctx context.Context, client *http.Client, source, dir string) (path, digest, servedBy string, cleanup func(), err error) {
	return download(ctx, client, source, dir, "", true)
}
