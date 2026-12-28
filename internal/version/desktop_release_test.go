package version

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var desktopFiles = []string{
	"radar-desktop_TAG_darwin_universal.zip",
	"radar-desktop_TAG_linux_amd64.AppImage",
	"radar-desktop_TAG_linux_amd64.deb",
	"radar-desktop_TAG_linux_amd64.rpm",
	"radar-desktop_TAG_linux_amd64.tar.gz",
	"radar-desktop_TAG_windows_amd64.zip",
}

func cliRelease(tag string) *githubRelease {
	r := releaseWithAssets(tag, "checksums.txt", "radar_"+tag+"_darwin_arm64.tar.gz", "radar_"+tag+"_linux_amd64.tar.gz", "radar_"+tag+"_windows_amd64.zip")
	r.HTMLURL = "https://example.test/" + tag
	return r
}

// fullRelease has every desktop file except those whose name contains one of
// the without strings.
func fullRelease(tag string, without ...string) *githubRelease {
	r := cliRelease(tag)
next:
	for _, f := range append([]string{desktopChecksums}, desktopFiles...) {
		for _, w := range without {
			if strings.Contains(f, w) {
				continue next
			}
		}
		r.Assets = append(r.Assets, githubAsset{Name: strings.ReplaceAll(f, "TAG", tag), State: "uploaded"})
	}
	return r
}

type fakeGitHub struct {
	latest     *githubRelease
	list       []*githubRelease
	listStatus int
	listCalls  int
}

func (f *fakeGitHub) start(t *testing.T, current, goos, goarch, manual string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list" {
			_ = json.NewEncoder(w).Encode(f.latest)
			return
		}
		f.listCalls++
		if f.listStatus != 0 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(f.listStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(f.list)
	}))
	t.Setenv("RADAR_DISABLE_VERSION_CHECK", "")
	prevReleases, prevGitHub, prevList, prevCurrent, prevPlatform, prevDesktop := releasesURL, githubURL, githubListURL, Current, desktopPlatform, isDesktop
	releasesURL, githubURL, githubListURL = srv.URL+"/latest", srv.URL+"/latest", srv.URL+"/list"
	desktopPlatform.os, desktopPlatform.arch = goos, goarch
	SetCurrent(current)
	SetDesktop(true)
	SetManualUpdate(manual)
	resetUpdateCache()
	t.Cleanup(func() {
		srv.Close()
		releasesURL, githubURL, githubListURL, desktopPlatform = prevReleases, prevGitHub, prevList, prevPlatform
		SetCurrent(prevCurrent)
		SetDesktop(prevDesktop)
		SetManualUpdate("")
		resetUpdateCache()
	})
}

func TestDesktopIsOfferedOnlyAReleaseItCanInstall(t *testing.T) {
	uploading := fullRelease("v1.24.2")
	for i := range uploading.Assets {
		if strings.HasSuffix(uploading.Assets[i].Name, "_darwin_universal.zip") {
			uploading.Assets[i].State = "starter"
		}
	}
	prerelease := fullRelease("v1.24.2-rc.1")
	prerelease.Prerelease = true
	draft := fullRelease("v1.24.2")
	draft.Draft = true
	older := []*githubRelease{fullRelease("v1.24.0"), fullRelease("v1.24.1"), fullRelease("v1.23.1")}

	for _, tc := range []struct {
		name         string
		current      string
		goos, goarch string
		manual       string
		latest       *githubRelease
		list         []*githubRelease
		want         string
		offered      bool
		listCalls    int
	}{
		{name: "complete release needs no second request", current: "1.24.1", goos: "darwin", goarch: "arm64", latest: fullRelease("v1.24.2"), want: "1.24.2", offered: true},
		{name: "already on the newest", current: "1.24.2", goos: "darwin", goarch: "arm64", latest: cliRelease("v1.24.2"), want: "1.24.2"},
		{name: "CLI files only, an earlier release is newer", current: "1.24.0", goos: "darwin", goarch: "arm64", latest: cliRelease("v1.24.2"), list: older, want: "1.24.1", offered: true, listCalls: 1},
		{name: "CLI files only, nothing newer to install", current: "1.24.1", goos: "windows", goarch: "amd64", latest: cliRelease("v1.24.2"), list: older, want: "1.24.1", listCalls: 1},
		{name: "one platform missing: that platform waits", current: "1.24.1", goos: "darwin", goarch: "arm64", latest: fullRelease("v1.24.2", "darwin"), list: older, want: "1.24.1", listCalls: 1},
		{name: "one platform missing: the others update", current: "1.24.1", goos: "linux", goarch: "amd64", latest: fullRelease("v1.24.2", "darwin"), want: "1.24.2", offered: true},
		{name: "checksums not uploaded yet", current: "1.24.1", goos: "linux", goarch: "amd64", latest: fullRelease("v1.24.2", desktopChecksums), list: older, want: "1.24.1", listCalls: 1},
		{name: "file still uploading", current: "1.24.1", goos: "darwin", goarch: "arm64", latest: uploading, list: older, want: "1.24.1", listCalls: 1},
		{name: "AppImage missing", current: "1.24.0", goos: "linux", goarch: "amd64", manual: "appimage", latest: fullRelease("v1.24.2", "AppImage"), list: older, want: "1.24.1", offered: true, listCalls: 1},
		{name: "AppImage needs only its own file", current: "1.24.1", goos: "linux", goarch: "amd64", manual: "appimage", latest: fullRelease("v1.24.2", "tar.gz", desktopChecksums), want: "1.24.2", offered: true},
		{name: "a manual download does not need the checksums", current: "1.24.1", goos: "windows", goarch: "amd64", manual: "download", latest: fullRelease("v1.24.2", desktopChecksums), want: "1.24.2", offered: true},
		{name: "package install with only one package", current: "1.24.0", goos: "linux", goarch: "amd64", manual: "package", latest: fullRelease("v1.24.2", ".rpm"), list: older, want: "1.24.1", offered: true, listCalls: 1},
		{name: "prereleases and drafts are not offered", current: "1.24.1", goos: "darwin", goarch: "arm64", latest: cliRelease("v1.24.2"), list: append([]*githubRelease{prerelease, draft}, older...), want: "1.24.1", listCalls: 1},
		{name: "a release above Latest is not offered", current: "1.24.0", goos: "darwin", goarch: "arm64", latest: cliRelease("v1.24.2"), list: append([]*githubRelease{fullRelease("v1.25.0")}, older...), want: "1.24.1", offered: true, listCalls: 1},
		{name: "platform without desktop builds", current: "1.24.0", goos: "linux", goarch: "arm64", latest: fullRelease("v1.24.2"), list: older, want: "", listCalls: 1},
		{name: "development build reports the newest release", current: "1.24.1-3-gabcdef0", goos: "darwin", goarch: "arm64", latest: cliRelease("v1.24.2"), want: "1.24.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh := &fakeGitHub{latest: tc.latest, list: tc.list}
			gh.start(t, tc.current, tc.goos, tc.goarch, tc.manual)

			got := CheckForUpdate(context.Background())
			if got.Error != "" || got.LatestVersion != tc.want || got.UpdateAvail != tc.offered {
				t.Fatalf("got %q offered=%v error=%q, want %q offered=%v", got.LatestVersion, got.UpdateAvail, got.Error, tc.want, tc.offered)
			}
			if pending := map[bool]string{true: "1.24.2"}[tc.listCalls > 0]; got.PendingVersion != pending {
				t.Errorf("pending version %q, want %q", got.PendingVersion, pending)
			}
			if tc.offered && got.ReleaseURL != "https://example.test/v"+tc.want {
				t.Errorf("release URL %q does not match the offered version", got.ReleaseURL)
			}
			if gh.listCalls != tc.listCalls {
				t.Errorf("listed releases %d times, want %d", gh.listCalls, tc.listCalls)
			}

			if tc.manual != "" {
				return
			}
			release, asset, err := FetchDesktopUpdate(context.Background())
			if !tc.offered {
				if err == nil {
					t.Errorf("the updater would install %s, which was not offered", release.TagName)
				}
				return
			}
			if err != nil || release.TagName != "v"+tc.want || asset == nil {
				t.Errorf("the updater found %+v, %+v, %v; want the offered %s", release, asset, err, tc.want)
			}
		})
	}
}

func TestDesktopCheckFailsWhenReleasesCannotBeListed(t *testing.T) {
	gh := &fakeGitHub{latest: cliRelease("v1.24.2"), listStatus: http.StatusForbidden}
	gh.start(t, "1.24.0", "darwin", "arm64", "")

	got := CheckForUpdate(context.Background())
	if got.UpdateAvail || got.LatestVersion != "" || got.PendingVersion != "1.24.2" || !strings.Contains(got.Error, "request limit") {
		t.Errorf("got %+v, want an error naming the request limit and no offer", got)
	}
	if release, _, err := FetchDesktopUpdate(context.Background()); err == nil || !strings.Contains(err.Error(), "request limit") {
		t.Errorf("the updater found %+v, %v; want the request limit error", release, err)
	}
}

func TestDesktopOffersAPendingReleaseOnceItsFilesExist(t *testing.T) {
	gh := &fakeGitHub{latest: cliRelease("v1.24.2"), list: []*githubRelease{fullRelease("v1.24.1")}}
	gh.start(t, "1.24.1", "darwin", "arm64", "")
	age := func(by time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		entry := updateCache[""]
		entry.checkedAt = entry.checkedAt.Add(-by)
		updateCache[""] = entry
	}

	if got := CheckForUpdate(context.Background()); got.UpdateAvail || got.PendingVersion != "1.24.2" {
		t.Fatalf("got %+v, want 1.24.2 pending", got)
	}
	gh.latest = fullRelease("v1.24.2")
	age(cacheTTL - time.Minute)
	if got := CheckForUpdate(context.Background()); got.UpdateAvail {
		t.Fatal("a pending result must be cached for the usual hour")
	}
	age(2 * time.Minute)
	if got := CheckForUpdate(context.Background()); !got.UpdateAvail || got.PendingVersion != "" {
		t.Fatalf("got %+v, want 1.24.2 offered once its files exist", got)
	}
}

func TestDesktopFilesPublishedAfterALateRelayAnswer(t *testing.T) {
	gh := &fakeGitHub{latest: cliRelease("v1.24.2"), list: []*githubRelease{fullRelease("v1.24.2"), fullRelease("v1.24.1")}}
	gh.start(t, "1.24.1", "darwin", "arm64", "")

	got := CheckForUpdate(context.Background())
	if !got.UpdateAvail || got.LatestVersion != "1.24.2" || got.PendingVersion != "" {
		t.Errorf("got %+v, want 1.24.2 offered and nothing pending", got)
	}
}

func TestOtherInstallMethodsIgnoreDesktopFiles(t *testing.T) {
	gh := &fakeGitHub{latest: cliRelease("v1.24.2")}
	gh.start(t, "1.24.1", "darwin", "arm64", "")
	SetDesktop(false)

	got := CheckForUpdate(context.Background())
	if !got.UpdateAvail || got.LatestVersion != "1.24.2" || gh.listCalls != 0 {
		t.Errorf("got %+v with %d release lists, want 1.24.2 offered from one request", got, gh.listCalls)
	}
}
