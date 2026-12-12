package packageacquire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

const GitHubReleaseAPI = "https://api.github.com/repos/4piu/agent-teamup/releases"

var ErrReleaseNotFound = errors.New("release was not found")

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z][0-9A-Za-z.-]*)?$`)

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type releaseDocument struct {
	TagName    string         `json:"tag_name"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}

type Release struct {
	Version     string
	ArchiveName string
	ArchiveURL  string
	ChecksumURL string
}

// Release channels.
const (
	ChannelStable = "stable"
	ChannelDev    = "dev"
)

// devTag is the tag of the one rolling dev pre-release.
const devTag = "dev"

// ValidChannel reports whether value names a release channel.
func ValidChannel(value string) bool { return value == ChannelStable || value == ChannelDev }

// Platform is the asset platform of this program, <GOOS>_<GOARCH>.
func Platform() string { return toolchain.Platform }

var stableTagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// KnownPackage reports the packages a release carries: the manager, the room
// core and the first-party plugins.
func KnownPackage(name string) bool {
	return name == "teamup" || name == "core" || name == "webui" || name == "session-manager"
}

// ResolveRelease selects one first-party package asset for this computer and
// its published checksum metadata. requested is an exact version or "latest",
// which means the newest release in channel. An empty apiBase uses the
// first-party GitHub repository.
func ResolveRelease(ctx context.Context, client *http.Client, apiBase, channel, packageName, requested string) (Release, error) {
	return resolveRelease(ctx, client, apiBase, channel, packageName, requested, Platform())
}

func resolveRelease(ctx context.Context, client *http.Client, apiBase, channel, packageName, requested, platform string) (Release, error) {
	if !KnownPackage(packageName) {
		return Release{}, fmt.Errorf("unknown first-party package %q", packageName)
	}
	if !ValidChannel(channel) {
		return Release{}, fmt.Errorf("unsupported channel %s", channel)
	}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	if requested == "latest" {
		releases, err := readReleases(ctx, client, apiBase)
		if err != nil {
			return Release{}, err
		}
		best, found := newestRelease(releases, channel, packageName, platform)
		if !found {
			return Release{}, fmt.Errorf("%w: no %s release for this computer", ErrReleaseNotFound, channel)
		}
		return best, nil
	}
	return resolveExactRelease(ctx, client, apiBase, packageName, requested, platform)
}

// ResolveExactRelease selects the requested version without a release channel.
func ResolveExactRelease(ctx context.Context, client *http.Client, apiBase, packageName, version string) (Release, error) {
	if !KnownPackage(packageName) {
		return Release{}, fmt.Errorf("unknown first-party package %q", packageName)
	}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	return resolveExactRelease(ctx, client, apiBase, packageName, version, Platform())
}

func resolveExactRelease(ctx context.Context, client *http.Client, apiBase, packageName, version, platform string) (Release, error) {
	document, err := readExactRelease(ctx, client, apiBase, version)
	if err != nil {
		return Release{}, err
	}
	result, ok := releaseAssets(document, packageName, version, platform)
	if !ok {
		return Release{}, unavailableVersion(version)
	}
	return result, nil
}

func unavailableVersion(version string) error {
	return &unavailableRelease{version: version}
}

type unavailableRelease struct{ version string }

func (e *unavailableRelease) Error() string {
	return fmt.Sprintf("no release %s for this computer", e.version)
}

func (*unavailableRelease) Unwrap() error { return ErrReleaseNotFound }

func readExactRelease(ctx context.Context, client *http.Client, apiBase, version string) (releaseDocument, error) {
	if !versionPattern.MatchString(version) {
		return releaseDocument{}, fmt.Errorf("%w: release version must be an exact semantic version or latest", ErrReleaseNotFound)
	}
	tag := "v" + version
	if _, suffix, ok := strings.Cut(version, "-"); ok && strings.HasPrefix(suffix, "dev.") {
		tag = devTag
	}
	var document releaseDocument
	if err := fetchJSON(ctx, client, apiBase+"/tags/"+url.PathEscape(tag), &document); err != nil {
		var status *ReleaseHTTPError
		if errors.As(err, &status) && status.Status == http.StatusNotFound {
			return releaseDocument{}, unavailableVersion(version)
		}
		return releaseDocument{}, err
	}
	if document.Draft || document.TagName != tag || (stableTagPattern.MatchString(tag) && document.Prerelease) {
		return releaseDocument{}, unavailableVersion(version)
	}
	return document, nil
}

// readReleases reads the project's release list, the bounded pages it
// discovery uses.
func readReleases(ctx context.Context, client *http.Client, apiBase string) ([]releaseDocument, error) {
	var all []releaseDocument
	for page := 1; page <= 5; page++ {
		var releases []releaseDocument
		endpoint := fmt.Sprintf("%s?per_page=100&page=%d", apiBase, page)
		if err := fetchJSON(ctx, client, endpoint, &releases); err != nil {
			return nil, err
		}
		all = append(all, releases...)
		if len(releases) < 100 {
			return all, nil
		}
	}
	return nil, errors.New("release history exceeds bounded discovery window; select an exact version")
}

func newestRelease(releases []releaseDocument, channel, name, platform string) (Release, bool) {
	var best Release
	found := false
	for _, candidate := range releases {
		result, ok := channelRelease(candidate, channel, name, platform)
		if ok && (!found || CompareVersions(result.Version, best.Version) > 0) {
			best, found = result, true
		}
	}
	return best, found
}

// NewestVersions reads the release list once and returns, for each named
// package that has a release for this computer in channel, its newest
// version. A package without one is absent from the map.
func NewestVersions(ctx context.Context, client *http.Client, apiBase, channel string, packages []string) (map[string]string, error) {
	if !ValidChannel(channel) {
		return nil, fmt.Errorf("unsupported channel %s", channel)
	}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	releases, err := readReleases(ctx, client, apiBase)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, name := range packages {
		if !KnownPackage(name) {
			continue
		}
		if best, ok := newestRelease(releases, channel, name, Platform()); ok {
			out[name] = best.Version
		}
	}
	return out, nil
}

// channelRelease returns its asset for the
// platform. The dev release carries its version in its asset names.
func channelRelease(document releaseDocument, channel, name, platform string) (Release, bool) {
	if document.Draft {
		return Release{}, false
	}
	if stableTagPattern.MatchString(document.TagName) {
		if document.Prerelease {
			return Release{}, false
		}
		return releaseAssets(document, name, strings.TrimPrefix(document.TagName, "v"), platform)
	}
	if channel == ChannelDev && document.TagName == devTag {
		prefix, suffix := archivePrefix(name)+"_", "_"+platform+".tar.gz"
		for _, asset := range document.Assets {
			if !strings.HasPrefix(asset.Name, prefix) || !strings.HasSuffix(asset.Name, suffix) || len(asset.Name) <= len(prefix)+len(suffix) {
				continue
			}
			version := asset.Name[len(prefix) : len(asset.Name)-len(suffix)]
			if versionPattern.MatchString(version) {
				return releaseAssets(document, name, version, platform)
			}
		}
	}
	return Release{}, false
}

func archivePrefix(name string) string {
	if name == "teamup" {
		return "teamup"
	}
	return "teamup-" + name
}

func releaseAssets(document releaseDocument, name, version, platform string) (Release, bool) {
	archive := archivePrefix(name) + "_" + version + "_" + platform + ".tar.gz"
	checksum := archive + ".sha256"
	if name == "core" || name == "teamup" {
		checksum = "SHA256SUMS"
	}
	result := Release{Version: version, ArchiveName: archive}
	archiveCount, checksumCount := 0, 0
	for _, asset := range document.Assets {
		if asset.Name == archive {
			result.ArchiveURL = asset.URL
			archiveCount++
		}
		if asset.Name == checksum {
			result.ChecksumURL = asset.URL
			checksumCount++
		}
	}
	return result, archiveCount == 1 && checksumCount == 1 && result.ArchiveURL != "" && result.ChecksumURL != ""
}

// CompareVersions orders two versions by Semantic Versioning 2.0 precedence
// It returns 1, 0 or -1.
func CompareVersions(a, b string) int {
	coreA, preA, _ := strings.Cut(a, "-")
	coreB, preB, _ := strings.Cut(b, "-")
	left, right := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for index := 0; index < 3 && index < len(left) && index < len(right); index++ {
		if c := compareNumbers(left[index], right[index]); c != 0 {
			return c
		}
	}
	switch {
	case preA == "" && preB == "":
		return 0
	case preA == "":
		return 1
	case preB == "":
		return -1
	}
	x, y := strings.Split(preA, "."), strings.Split(preB, ".")
	for index := 0; index < len(x) && index < len(y); index++ {
		numX, numY := isNumeric(x[index]), isNumeric(y[index])
		switch {
		case numX && numY:
			if c := compareNumbers(x[index], y[index]); c != 0 {
				return c
			}
		case numX:
			return -1
		case numY:
			return 1
		default:
			if c := strings.Compare(x[index], y[index]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(x) > len(y):
		return 1
	case len(x) < len(y):
		return -1
	}
	return 0
}

func isNumeric(value string) bool {
	return value != "" && strings.Trim(value, "0123456789") == ""
}

func compareNumbers(a, b string) int {
	l, r := trimZero(a), trimZero(b)
	if len(l) != len(r) {
		if len(l) > len(r) {
			return 1
		}
		return -1
	}
	return strings.Compare(l, r)
}

func trimZero(value string) string {
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return "0"
	}
	return value
}

// DevBase is the base version of the next dev : the patch after
// the highest stable tag vX.Y.Z in tags, or 0.1.0 when there is none.
func DevBase(tags []string) string {
	best := ""
	for _, tag := range tags {
		if stableTagPattern.MatchString(tag) && (best == "" || CompareVersions(tag[1:], best) > 0) {
			best = tag[1:]
		}
	}
	if best == "" {
		return "0.1.0"
	}
	parts := strings.Split(best, ".")
	patch, _ := strconv.ParseUint(parts[2], 10, 64)
	return fmt.Sprintf("%s.%s.%d", parts[0], parts[1], patch+1)
}

// ReleaseChecksum reads an adjacent checksum asset and finds the named archive.
func ReleaseChecksum(ctx context.Context, client *http.Client, source, archiveName string) (string, error) {
	data, err := fetchBounded(ctx, client, source, 64<<10)
	if err != nil {
		return "", err
	}
	var selected string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == archiveName && isDigest(fields[0]) {
			if selected != "" {
				return "", errors.New("published checksum names the selected archive more than once")
			}
			selected = fields[0]
		}
	}
	if selected != "" {
		return selected, nil
	}
	return "", errors.New("published checksum does not name the selected archive")
}

func fetchJSON(ctx context.Context, client *http.Client, source string, destination any) error {
	data, err := fetchBounded(ctx, client, source, 2<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, destination); err != nil {
		return fmt.Errorf("decode release metadata: %w", err)
	}
	return nil
}

func fetchBounded(ctx context.Context, client *http.Client, source string, limit int64) ([]byte, error) {
	if err := validateURL(source); err != nil {
		return nil, err
	}
	client = safeClient(client, 30*time.Second, true)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "teamup-manager")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, &ReleaseHTTPError{Status: response.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("release metadata exceeds size limit")
	}
	return data, nil
}
