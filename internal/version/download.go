package version

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
)

// githubAsset represents a single file attached to a GitHub release.
type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	State              string `json:"state"`
}

// uploaded is false for a file still being uploaded or left by a failed upload.
func (a *githubAsset) uploaded() bool { return a.State == "uploaded" }

// desktopChecksums is the checksums file of the desktop release assets.
const desktopChecksums = "checksums-desktop.txt"

// desktopPlatform is the platform whose desktop files are looked for.
var desktopPlatform = struct{ os, arch string }{runtime.GOOS, runtime.GOARCH}

// FetchDesktopUpdate finds the release the in-app updater should install, by
// the same rule the update check uses to offer one, and its file for this
// platform.
func FetchDesktopUpdate(ctx context.Context) (*githubRelease, *githubAsset, error) {
	if IsDevelopmentBuild() {
		return nil, nil, fmt.Errorf("a development build (%s) does not update itself", Current)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var latest githubRelease
	if err := getGitHubJSON(ctx, githubURL, &latest); err != nil {
		return nil, nil, fmt.Errorf("fetch release: %w", err)
	}
	release, err := newestDesktopRelease(ctx, &latest)
	if err != nil {
		return nil, nil, err
	}
	if release != nil {
		newer, err := isNewerVersion(release.TagName, Current)
		if err != nil {
			return nil, nil, err
		}
		if asset := FindDesktopAsset(release, desktopPlatform.os, desktopPlatform.arch); newer && asset != nil {
			return release, asset, nil
		}
	}
	return nil, nil, errors.New("no newer Radar is available for this computer yet")
}

// newestDesktopRelease returns latest when this desktop install can update to
// it, or when it isn't newer than the running version anyway. Otherwise it
// returns the newest earlier stable release this install can use, or nil when
// there is none.
//
// A release is published with its CLI files first and its desktop files minutes
// later, or never when a desktop build fails. Nothing above latest is
// considered. To withdraw a release for good, delete it or mark it a
// prerelease: one only passed over by moving GitHub's "Latest" mark back can be
// picked again here once a later release is Latest.
func newestDesktopRelease(ctx context.Context, latest *githubRelease) (*githubRelease, error) {
	newer, err := isNewerVersion(latest.TagName, Current)
	if err != nil {
		return nil, fmt.Errorf("version comparison failed: %w", err)
	}
	if !newer || hasDesktopBuild(latest) {
		return latest, nil
	}
	limit, err := semver.NewVersion(latest.TagName)
	if err != nil {
		return nil, fmt.Errorf("parse latest version %q: %w", latest.TagName, err)
	}

	var releases []githubRelease
	if err := getGitHubJSON(ctx, githubListURL, &releases); err != nil {
		return nil, fmt.Errorf("%s has no download for this desktop app yet, and looking for an earlier release failed: %w", latest.TagName, err)
	}
	var best *githubRelease
	var bestVersion *semver.Version
	for i := range releases {
		r := &releases[i]
		if r.Draft || r.Prerelease || !IsReleaseVersion(r.TagName) || !hasDesktopBuild(r) {
			continue
		}
		v, err := semver.NewVersion(r.TagName)
		if err != nil || v.GreaterThan(limit) || (best != nil && !v.GreaterThan(bestVersion)) {
			continue
		}
		best, bestVersion = r, v
	}
	found := "no recent release has one"
	if best != nil {
		found = "using " + best.TagName
	}
	log.Printf("[version] %s has no desktop build for %s/%s; %s", latest.TagName, desktopPlatform.os, desktopPlatform.arch, found)
	return best, nil
}

// hasDesktopBuild reports whether release has the files this desktop install
// updates with (see UpdateInfo.ManualUpdate).
func hasDesktopBuild(release *githubRelease) bool {
	linuxFile := func(ext string) bool {
		return release.asset(desktopAssetName(release.TagName, desktopPlatform.os, desktopPlatform.arch, ext)) != nil
	}
	switch manualUpdate {
	case "appimage":
		return linuxFile("AppImage")
	case "package":
		// Radar doesn't know which of the two it was installed from.
		return linuxFile("deb") && linuxFile("rpm")
	case "download":
		return FindDesktopAsset(release, desktopPlatform.os, desktopPlatform.arch) != nil
	default:
		// The updater can't verify a download without the checksums, which are
		// uploaded last.
		return FindDesktopAsset(release, desktopPlatform.os, desktopPlatform.arch) != nil && release.asset(desktopChecksums) != nil
	}
}

func (r *githubRelease) asset(name string) *githubAsset {
	for i := range r.Assets {
		if r.Assets[i].Name == name && r.Assets[i].uploaded() {
			return &r.Assets[i]
		}
	}
	return nil
}

func getGitHubJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden &&
			(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "") {
			return fmt.Errorf("GitHub's request limit for this network was reached; try again in up to an hour")
		}
		return fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// FindDesktopAsset finds the file the in-app updater installs on a platform.
// Linux also ships a .deb, .rpm and .AppImage; the updater can only install the
// tarball.
func FindDesktopAsset(release *githubRelease, goos, goarch string) *githubAsset {
	arch, ext := goarch, "zip"
	switch goos {
	case "darwin":
		arch = "universal"
	case "linux":
		ext = "tar.gz"
	}
	return release.asset(desktopAssetName(release.TagName, goos, arch, ext))
}

func desktopAssetName(tag, goos, arch, ext string) string {
	return fmt.Sprintf("radar-desktop_%s_%s_%s.%s", tag, goos, arch, ext)
}

// ProgressFunc is called with bytes downloaded so far and total expected bytes.
type ProgressFunc func(downloaded, total int64)

// DownloadAsset downloads a release asset to the given destination path,
// reporting progress via the callback. The download goes to a temporary file
// first and is renamed on completion for atomicity.
func DownloadAsset(ctx context.Context, url string, dest string, progress ProgressFunc) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create download dir: %w", err)
	}

	client := &http.Client{Timeout: 30 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned HTTP %d", resp.StatusCode)
	}

	tmp := dest + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() {
		f.Close()
		os.Remove(tmp) // clean up on failure; no-op if renamed
	}()

	total := resp.ContentLength
	var downloaded int64

	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return fmt.Errorf("write: %w", err)
			}
			downloaded += int64(n)
			if progress != nil {
				progress(downloaded, total)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return fmt.Errorf("read: %w", readErr)
		}
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("rename: %w", err)
	}

	return nil
}

// checksumFor reads sha256sum output ("hash  name", or "hash *name" in binary
// mode, which is what sha256sum writes on Windows) and returns the hash for
// assetName.
func checksumFor(r io.Reader, assetName string) (string, error) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		parts := strings.Fields(scanner.Text())
		if len(parts) == 2 && strings.TrimPrefix(parts[1], "*") == assetName {
			return parts[0], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read checksums: %w", err)
	}
	return "", fmt.Errorf("no checksum found for %s", assetName)
}

// VerifyChecksum downloads the checksums file from the release and verifies
// that the given asset matches its expected SHA256 hash.
func VerifyChecksum(ctx context.Context, release *githubRelease, assetPath string, assetName string) error {
	checksums := release.asset(desktopChecksums)
	if checksums == nil {
		return fmt.Errorf("release is missing %s; cannot verify download integrity", desktopChecksums)
	}

	// Download checksums
	client := &http.Client{Timeout: 30 * time.Second}
	req, err := http.NewRequestWithContext(ctx, "GET", checksums.BrowserDownloadURL, nil)
	if err != nil {
		return fmt.Errorf("create checksum request: %w", err)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checksums download returned HTTP %d", resp.StatusCode)
	}

	expectedHash, err := checksumFor(resp.Body, assetName)
	if err != nil {
		return err
	}

	// Hash the downloaded file
	f, err := os.Open(assetPath)
	if err != nil {
		return fmt.Errorf("open asset for verification: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash asset: %w", err)
	}

	actualHash := hex.EncodeToString(h.Sum(nil))
	if actualHash != expectedHash {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expectedHash, actualHash)
	}

	log.Printf("[updater] Checksum verified for %s", assetName)
	return nil
}

// UpdatesDir returns the path to the updates directory (~/.radar/updates/).
func UpdatesDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home dir: %w", err)
	}
	dir := filepath.Join(home, ".radar", "updates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create updates dir: %w", err)
	}
	return dir, nil
}
