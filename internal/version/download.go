package version

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
		if newer {
			return release, FindDesktopAsset(release, desktopPlatform.os, desktopPlatform.arch), nil
		}
	}
	return nil, nil, fmt.Errorf("no release newer than %s has a desktop build for %s/%s yet",
		Current, desktopPlatform.os, desktopPlatform.arch)
}

// newestDesktopRelease returns latest when this desktop install can update to
// it. A release is published with its CLI files first and its desktop files
// minutes later, or never when a desktop build fails; until then it returns the
// newest earlier stable release this install can use, or nil when there is none.
// Nothing above latest is considered, so moving GitHub's "Latest" mark back to
// an older release withdraws the newer one.
func newestDesktopRelease(ctx context.Context, latest *githubRelease) (*githubRelease, error) {
	if hasDesktopBuild(latest) {
		return latest, nil
	}
	limit, err := semver.NewVersion(latest.TagName)
	if err != nil {
		return nil, fmt.Errorf("parse latest version %q: %w", latest.TagName, err)
	}

	var releases []githubRelease
	if err := getGitHubJSON(ctx, githubListURL, &releases); err != nil {
		return nil, fmt.Errorf("list releases: %w", err)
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
	// Uploaded after every other desktop file, and the updater can't verify a
	// download without it.
	if release.asset(desktopChecksums) == nil {
		return false
	}
	linuxFile := func(ext string) bool {
		return release.asset(fmt.Sprintf("radar-desktop_%s_%s_%s.%s", release.TagName, desktopPlatform.os, desktopPlatform.arch, ext)) != nil
	}
	switch manualUpdate {
	case "appimage":
		return linuxFile("AppImage")
	case "package":
		// Radar doesn't know which of the two it was installed from.
		return linuxFile("deb") && linuxFile("rpm")
	default:
		return FindDesktopAsset(release, desktopPlatform.os, desktopPlatform.arch) != nil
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
		if resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return fmt.Errorf("GitHub's request limit for this network was reached; try again within an hour")
		}
		return fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// FindDesktopAsset finds the desktop asset for the current OS and architecture.
// Asset naming convention: radar-desktop_vX.Y.Z_{os}_{arch}.{ext}
func FindDesktopAsset(release *githubRelease, goos, goarch string) *githubAsset {
	// Normalize arch for asset matching
	arch := goarch
	if goos == "darwin" {
		arch = "universal"
	}

	// Linux ships several formats for one platform (.tar.gz, .deb, .rpm,
	// .AppImage); the updater can only install the tarball.
	if goos == "linux" {
		return release.asset(fmt.Sprintf("radar-desktop_%s_linux_%s.tar.gz", release.TagName, arch))
	}

	// Build expected prefix: radar-desktop_ (version will vary)
	suffix := fmt.Sprintf("_%s_%s.", goos, arch)

	for i := range release.Assets {
		a := &release.Assets[i]
		if strings.HasPrefix(a.Name, "radar-desktop_") && strings.Contains(a.Name, suffix) && a.uploaded() {
			return a
		}
	}
	return nil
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

// DesktopAssetName returns the expected asset filename for the current platform.
func DesktopAssetName(version string) string {
	goos := runtime.GOOS
	arch := runtime.GOARCH
	if goos == "darwin" {
		arch = "universal"
	}

	ext := "tar.gz"
	if goos == "darwin" || goos == "windows" {
		ext = "zip"
	}

	return fmt.Sprintf("radar-desktop_%s_%s_%s.%s", version, goos, arch, ext)
}
