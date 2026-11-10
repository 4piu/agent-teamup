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
	"strings"
	"time"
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

// ResolveRelease selects one first-party package asset and its published
// checksum metadata. An empty apiBase uses the first-party GitHub repository.
func ResolveRelease(ctx context.Context, client *http.Client, apiBase, packageName, requested string) (Release, error) {
	if packageName != "core" && packageName != "webui" && packageName != "session-manager" && packageName != "discord-bridge" {
		return Release{}, fmt.Errorf("unknown first-party package %q", packageName)
	}
	if apiBase == "" {
		apiBase = GitHubReleaseAPI
	}
	var selected releaseDocument
	if requested == "latest" {
		found := false
		for page := 1; page <= 5; page++ {
			var releases []releaseDocument
			endpoint := fmt.Sprintf("%s?per_page=100&page=%d", apiBase, page)
			if err := fetchJSON(ctx, client, endpoint, &releases); err != nil {
				return Release{}, err
			}
			for _, candidate := range releases {
				version := strings.TrimPrefix(candidate.TagName, "v")
				if candidate.Draft || candidate.Prerelease || !versionPattern.MatchString(version) || strings.Contains(version, "-") {
					continue
				}
				if _, ok := releaseAssets(candidate, packageName, version); !ok {
					continue
				}
				if !found || compareStable(version, strings.TrimPrefix(selected.TagName, "v")) > 0 {
					selected, found = candidate, true
				}
			}
			if len(releases) < 100 {
				break
			}
			if page == 5 {
				return Release{}, errors.New("release history exceeds bounded discovery window; select an exact version")
			}
		}
		if !found {
			return Release{}, fmt.Errorf("%w: no eligible stable first-party release contains this package and checksum", ErrReleaseNotFound)
		}
	} else {
		if !versionPattern.MatchString(requested) {
			return Release{}, fmt.Errorf("%w: release version must be an exact semantic version or latest", ErrReleaseNotFound)
		}
		endpoint := apiBase + "/tags/" + url.PathEscape("v"+requested)
		if err := fetchJSON(ctx, client, endpoint, &selected); err != nil {
			var status *ReleaseHTTPError
			if !errors.As(err, &status) || status.Status != 404 {
				return Release{}, err
			}
			// Stable release tags have both documented spellings, vX.Y.Z and X.Y.Z.
			if err := fetchJSON(ctx, client, apiBase+"/tags/"+url.PathEscape(requested), &selected); err != nil {
				return Release{}, err
			}
		}
		if selected.Draft || (selected.TagName != "v"+requested && selected.TagName != requested) {
			return Release{}, fmt.Errorf("%w: requested release tag is unavailable or draft", ErrReleaseNotFound)
		}
	}
	version := strings.TrimPrefix(selected.TagName, "v")
	result, ok := releaseAssets(selected, packageName, version)
	if !ok {
		return Release{}, fmt.Errorf("%w: release lacks matching archive and checksum asset", ErrReleaseNotFound)
	}
	return result, nil
}

func releaseAssets(document releaseDocument, name, version string) (Release, bool) {
	archive := "teamup-" + name + "_" + version + "_linux_amd64.tar.gz"
	checksum := archive + ".sha256"
	if name == "core" {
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

func compareStable(a, b string) int {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for index := 0; index < 3; index++ {
		l, r := trimZero(left[index]), trimZero(right[index])
		if len(l) != len(r) {
			if len(l) > len(r) {
				return 1
			}
			return -1
		}
		if l != r {
			if l > r {
				return 1
			}
			return -1
		}
	}
	return 0
}

func trimZero(value string) string {
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return "0"
	}
	return value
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
