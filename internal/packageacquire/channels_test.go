package packageacquire

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChannelValues(t *testing.T) {
	// The retired channel is only a rejection fixture.
	const retiredChannel = "night" + "ly"
	for _, tc := range []struct {
		value string
		valid bool
	}{{"stable", true}, {"dev", true}, {retiredChannel, false}} {
		if got := ValidChannel(tc.value); got != tc.valid {
			t.Errorf("ValidChannel(%q) = %t, want %t", tc.value, got, tc.valid)
		}
	}
}

func TestVersionPrecedence(t *testing.T) {
	ordered := []string{
		"0.1.0-dev.202612050600", "0.1.0", "0.1.1-dev.202612060600", "0.1.1", "0.2.0", "0.10.0", "1.0.0-alpha", "1.0.0-alpha.1",
		"1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := CompareVersions(ordered[i], ordered[j]); got != want {
				t.Fatalf("CompareVersions(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestDevBase(t *testing.T) {
	for _, c := range []struct {
		tags []string
		want string
	}{
		{nil, "0.1.0"},
		{[]string{"dev", "v0.0.1-test", "latest"}, "0.1.0"},
		{[]string{"v0.1.0", "v0.1.2"}, "0.1.3"},
		{[]string{"v0.1.2", "v0.1.10", "v0.1.9"}, "0.1.11"},
		{[]string{"v1.2.3", "v0.9.9", "dev"}, "1.2.4"},
	} {
		if got := DevBase(c.tags); got != c.want {
			t.Fatalf("DevBase(%v) = %s, want %s", c.tags, got, c.want)
		}
	}
}

func fakeRelease(tag string, prerelease, draft bool, version, platform string, plugins ...string) string {
	assets := []string{}
	add := func(name string) {
		assets = append(assets, fmt.Sprintf(`{"name":%q,"browser_download_url":"https://example.test/%s"}`, name, name))
	}
	add("teamup_" + version + "_" + platform + ".tar.gz")
	add("teamup-core_" + version + "_" + platform + ".tar.gz")
	add("SHA256SUMS")
	for _, p := range plugins {
		add("teamup-" + p + "_" + version + "_" + platform + ".tar.gz")
		add("teamup-" + p + "_" + version + "_" + platform + ".tar.gz.sha256")
	}
	return fmt.Sprintf(`{"tag_name":%q,"prerelease":%t,"draft":%t,"assets":[%s]}`, tag, prerelease, draft, strings.Join(assets, ","))
}

func releaseServer(t *testing.T, releases ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "["+strings.Join(releases, ",")+"]")
	}))
	t.Cleanup(server.Close)
	return server
}

func TestChannelFiltering(t *testing.T) {
	server := releaseServer(t,
		fakeRelease("v0.1.0", false, false, "0.1.0", Platform(), "webui"),
		fakeRelease("v0.1.1", false, true, "0.1.1", Platform(), "webui"),
		fakeRelease("v0.2.0-rc.1", true, false, "0.2.0-rc.1", Platform(), "webui"),
		fakeRelease("v0.1.5", true, false, "0.1.5", Platform(), "webui"),
		fakeRelease("dev", true, false, "0.1.1-dev.202612060600", Platform(), "webui"),
	)
	for _, c := range []struct{ channel, want string }{{ChannelStable, "0.1.0"}, {ChannelDev, "0.1.1-dev.202612060600"}} {
		got, err := ResolveRelease(context.Background(), server.Client(), server.URL, c.channel, "webui", "latest")
		if err != nil || got.Version != c.want {
			t.Fatalf("%s: %+v %v", c.channel, got, err)
		}
		catalog := ReadPluginCatalog(context.Background(), server.Client(), server.URL, c.channel)
		if catalog.State != "available" || catalog.Plugins[0].NewestVersion != c.want {
			t.Fatalf("%s catalog: %+v", c.channel, catalog)
		}
	}
	// A dev older than the newest stable loses to the stable.
	server = releaseServer(t,
		fakeRelease("v0.1.1", false, false, "0.1.1", Platform()),
		fakeRelease("dev", true, false, "0.1.1-dev.202612060600", Platform()),
	)
	got, err := ResolveRelease(context.Background(), server.Client(), server.URL, ChannelDev, "core", "latest")
	if err != nil || got.Version != "0.1.1" {
		t.Fatalf("stable newer than dev: %+v %v", got, err)
	}
}

func TestResolveUsesThisComputersAsset(t *testing.T) {
	doc := func(platform string) releaseDocument {
		return releaseDocument{TagName: "v0.1.0", Assets: []releaseAsset{
			{Name: "teamup-webui_0.1.0_" + platform + ".tar.gz", URL: "a"},
			{Name: "teamup-webui_0.1.0_" + platform + ".tar.gz.sha256", URL: "s"},
		}}
	}
	for _, platform := range []string{"linux_amd64", "darwin_arm64"} {
		mixed := doc("linux_amd64")
		mixed.Assets = append(mixed.Assets, doc("darwin_arm64").Assets...)
		got, ok := channelRelease(mixed, ChannelStable, "webui", platform)
		if !ok || got.ArchiveName != "teamup-webui_0.1.0_"+platform+".tar.gz" {
			t.Fatalf("%s: %+v %v", platform, got, ok)
		}
	}
	if _, ok := channelRelease(doc("linux_amd64"), ChannelStable, "webui", "darwin_arm64"); ok {
		t.Fatal("a release without this platform's asset must not resolve")
	}
	server := releaseServer(t, fakeRelease("v0.1.0", false, false, "0.1.0", "plan9_mips"))
	if _, err := ResolveRelease(context.Background(), server.Client(), server.URL, ChannelStable, "core", "latest"); err == nil || !strings.Contains(err.Error(), "no stable release for this computer") {
		t.Fatalf("no asset: %v", err)
	}
	if catalog := ReadPluginCatalog(context.Background(), server.Client(), server.URL, ChannelStable); catalog.State != "none" {
		t.Fatalf("catalog %+v", catalog)
	}
}

func TestResolveExactStableAndRollingDevVersions(t *testing.T) {
	const stable = "0.2.3"
	const dev = "0.2.4-dev.202612120600"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tags/v" + stable:
			fmt.Fprint(w, fakeRelease("v"+stable, false, false, stable, Platform()))
		case "/tags/dev":
			fmt.Fprint(w, fakeRelease("dev", true, false, dev, Platform()))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	for _, version := range []string{stable, dev} {
		asset, err := ResolveRelease(context.Background(), server.Client(), server.URL, ChannelStable, "core", version)
		if err != nil || asset.Version != version {
			t.Errorf("resolve %s: %+v, %v", version, asset, err)
		}
	}
	const old = "0.2.4-dev.202612110600"
	_, err := ResolveRelease(context.Background(), server.Client(), server.URL, ChannelDev, "core", old)
	if err == nil || err.Error() != "no release "+old+" for this computer" {
		t.Errorf("resolve superseded version: %v", err)
	}
}
