package version

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/launchday"
)

var (
	releasesURL = "https://releases.skyhook.io/radar/latest"
	githubURL   = "https://api.github.com/repos/skyhook-io/radar/releases/latest"
	// Ten is far more than the releases in a row that could lack a desktop build.
	githubListURL = "https://api.github.com/repos/skyhook-io/radar/releases?per_page=10"

	// Current is the current version of Radar, set at build time
	Current = "dev"

	// isDesktop is set to true when running as a desktop app (Wails).
	// Controls install method detection and enables in-app update flow.
	isDesktop bool
	// manualUpdate is set when the desktop app cannot update itself.
	manualUpdate string

	mu               sync.Mutex
	updateCache      = map[string]updateCacheEntry{}
	cacheTTL         = 1 * time.Hour
	errorTTL         = 5 * time.Minute
	disabledByFlag   bool
	lastManualResult *UpdateInfo
)

type updateCacheEntry struct {
	result    *UpdateInfo
	checkedAt time.Time
	loading   chan struct{}
}

// InstallMethod represents how Radar was installed
type InstallMethod string

const (
	InstallHomebrew InstallMethod = "homebrew"
	InstallKrew     InstallMethod = "krew"
	InstallScoop    InstallMethod = "scoop"
	InstallDirect   InstallMethod = "direct"
	InstallDesktop  InstallMethod = "desktop"
)

// UpdateInfo contains version update information
type UpdateInfo struct {
	CurrentVersion string        `json:"currentVersion"`
	BuildChannel   string        `json:"buildChannel"`
	LatestVersion  string        `json:"latestVersion,omitempty"`
	UpdateAvail    bool          `json:"updateAvailable"`
	ReleaseURL     string        `json:"releaseUrl,omitempty"`
	ReleaseNotes   string        `json:"releaseNotes,omitempty"`
	InstallMethod  InstallMethod `json:"installMethod"`
	UpdateCommand  string        `json:"updateCommand,omitempty"`
	// ManualUpdate is set for a desktop install that cannot update itself, and
	// says how the user gets the new version instead: "appimage" (download the
	// new AppImage), "package" (install the new .deb/.rpm with the package
	// manager) or "download" (Radar can't write to its folder). Empty: the
	// in-app updater works.
	ManualUpdate string `json:"manualUpdate,omitempty"`
	// PendingVersion is a newer release that has no file for this desktop
	// install yet. LatestVersion is then the newest one it can use, or empty
	// when there is none or Error says it couldn't be looked up.
	PendingVersion string `json:"pendingVersion,omitempty"`
	Error          string `json:"error,omitempty"`
	// Added by WithProductHuntLaunch, not by the lookup.
	ProductHuntLaunch *launchday.Launch `json:"productHuntLaunch,omitempty"`
}

// githubRelease represents a GitHub release response
type githubRelease struct {
	TagName    string        `json:"tag_name"`
	HTMLURL    string        `json:"html_url"`
	Body       string        `json:"body"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Assets     []githubAsset `json:"assets"`
	// Added by releases.skyhook.io; absent from GitHub's own response.
	ProductHuntLaunch *launchday.Launch `json:"productHuntLaunch,omitempty"`
}

type checkOptions struct {
	source string
	manual bool
}

// WithProductHuntLaunch returns a copy of info carrying the effective Product
// Hunt launch, for any update result the UI reads. A copy, because a lookup can
// hand back the cached result itself.
func WithProductHuntLaunch(info *UpdateInfo) *UpdateInfo {
	out := *info
	launch := launchday.Current()
	out.ProductHuntLaunch = &launch
	return &out
}

// SetCurrent sets the current version (called from main)
func SetCurrent(v string) {
	Current = v
}

// SetDesktop marks this instance as a desktop app. Must be called before
// any version checks. When set, detectInstallMethod returns InstallDesktop
// which triggers the in-app update flow instead of showing CLI commands.
func SetDesktop(v bool) {
	isDesktop = v
}

// SetManualUpdate marks this desktop install as unable to update itself, with
// how the user updates instead (see UpdateInfo.ManualUpdate). Must be called
// before any version checks.
func SetManualUpdate(how string) {
	manualUpdate = how
}

// IsDesktop returns whether the current instance is running as a desktop app.
func IsDesktop() bool {
	return isDesktop
}

// InstallMethodName reports how this binary was installed, for usage reports.
func InstallMethodName() string {
	return string(detectInstallMethod())
}

// BuildChannelName reports the release channel of the running build.
func BuildChannelName() string {
	return string(buildChannel(Current))
}

// LocalInstalledAt returns when Radar first ran on this machine (the creation
// time of ~/.radar) as Unix seconds, or 0 when the platform can't tell.
func LocalInstalledAt() int64 {
	return radarDirBirthtime()
}

// IsDevelopmentBuild reports whether this is an unreleased build (source,
// git-describe, or "dev"). Such builds must never send usage reports: their
// installs are Skyhook's own and would pollute the data.
func IsDevelopmentBuild() bool {
	return buildChannel(Current) == buildChannelDevelopment
}

// SetDisabled sets whether automatic version checks are disabled via CLI flag.
func SetDisabled(disabled bool) {
	mu.Lock()
	defer mu.Unlock()
	disabledByFlag = disabled
}

// IsDisabled reports whether automatic version checks are disabled via CLI flag
// or RADAR_DISABLE_VERSION_CHECK.
func IsDisabled() bool {
	mu.Lock()
	flagDisabled := disabledByFlag
	mu.Unlock()
	if flagDisabled {
		return true
	}
	if v := os.Getenv("RADAR_DISABLE_VERSION_CHECK"); v == "1" || strings.EqualFold(v, "true") {
		return true
	}
	return false
}

const defaultReleasesURL = "https://github.com/skyhook-io/radar/releases"

func disabledUpdateInfo() *UpdateInfo {
	mu.Lock()
	if lastManualResult != nil && lastManualResult.CurrentVersion == Current {
		result := *lastManualResult
		mu.Unlock()
		return &result
	}
	mu.Unlock()
	method := detectInstallMethod()
	return &UpdateInfo{
		CurrentVersion: Current,
		BuildChannel:   BuildChannelName(),
		InstallMethod:  method,
		UpdateCommand:  getUpdateCommand(method),
		ManualUpdate:   manualUpdate,
		ReleaseURL:     defaultReleasesURL,
	}
}

// CheckForUpdate checks GitHub for the latest release
func CheckForUpdate(_ context.Context) *UpdateInfo {
	if IsDisabled() {
		return disabledUpdateInfo()
	}
	if buildChannel(Current) == buildChannelDevelopment {
		return checkForUpdateCached(checkOptions{source: "release-only"})
	}
	return checkForUpdateCached(checkOptions{})
}

// CheckForUpdateRelease returns release information using the release-only source.
func CheckForUpdateRelease(_ context.Context) *UpdateInfo {
	if IsDisabled() {
		return disabledUpdateInfo()
	}
	return checkForUpdateCached(checkOptions{source: "release-only"})
}

// CheckForUpdateManual performs one fresh, user-requested lookup without changing
// the automatic-check policy. Its last successful result stays visible while
// automatic checks are disabled.
func CheckForUpdateManual(ctx context.Context) *UpdateInfo {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result := fetchLatestRelease(ctx, checkOptions{source: "release-only", manual: true})
	if result.Error == "" {
		mu.Lock()
		copy := *result
		lastManualResult = &copy
		for _, source := range []string{"", "release-only"} {
			updateCache[source] = updateCacheEntry{result: &copy, checkedAt: time.Now()}
		}
		mu.Unlock()
	}
	return result
}

func RelayUpdateCheck(ctx context.Context) error {
	if IsDisabled() || buildChannel(Current) == buildChannelDevelopment {
		return nil
	}

	method := detectInstallMethod()
	params := url.Values{
		"v":       {Current},
		"os":      {runtime.GOOS},
		"arch":    {runtime.GOARCH},
		"method":  {string(method)},
		"mode":    {"in-cluster"},
		"channel": {string(buildChannel(Current))},
		"source":  {"browser-proxy"},
	}
	if installedAt := installTimestamp(ctx, "in-cluster"); installedAt != 0 {
		params.Set("t", strconv.FormatInt(installedAt, 10))
	}

	requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, fmt.Sprintf("%s?%s", releasesURL, params.Encode()), nil)
	if err != nil {
		return fmt.Errorf("create relayed update check: %w", err)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("send relayed update check: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("relayed update check returned %d", resp.StatusCode)
	}
	return nil
}

func checkForUpdateCached(options checkOptions) *UpdateInfo {
	for {
		mu.Lock()
		entry := updateCache[options.source]

		// Use shorter TTL for cached errors so transient failures recover quickly
		ttl := cacheTTL
		if entry.result != nil && entry.result.Error != "" {
			ttl = errorTTL
		}

		if entry.result != nil && time.Since(entry.checkedAt) < ttl {
			result := *entry.result
			mu.Unlock()
			return &result
		}
		if entry.loading != nil {
			loading := entry.loading
			mu.Unlock()
			<-loading
			continue
		}

		loading := make(chan struct{})
		entry.loading = loading
		updateCache[options.source] = entry
		mu.Unlock()

		// Use a background context so request cancellation doesn't poison the cache.
		fetchCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		result := fetchLatestRelease(fetchCtx, options)
		cancel()

		mu.Lock()
		// A completed manual lookup supersedes an automatic request still in flight.
		if latest := updateCache[options.source]; latest.loading == loading {
			updateCache[options.source] = updateCacheEntry{result: result, checkedAt: time.Now()}
		} else {
			copy := *latest.result
			result = &copy
		}
		close(loading)
		mu.Unlock()

		return result
	}
}

func fetchLatestRelease(ctx context.Context, options checkOptions) *UpdateInfo {
	method := detectInstallMethod()
	result := &UpdateInfo{
		CurrentVersion: Current,
		BuildChannel:   BuildChannelName(),
		InstallMethod:  method,
		UpdateCommand:  getUpdateCommand(method),
		ManualUpdate:   manualUpdate,
	}

	if !options.manual && (IsDisabled() || Current == "dev") {
		return result
	}

	client := &http.Client{Timeout: 10 * time.Second}

	mode := "local"
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		mode = "in-cluster"
	}
	params := url.Values{
		"v":       {Current},
		"os":      {runtime.GOOS},
		"arch":    {runtime.GOARCH},
		"method":  {string(method)},
		"mode":    {mode},
		"channel": {string(buildChannel(Current))},
	}
	if installedAt := installTimestamp(ctx, mode); installedAt != 0 {
		params.Set("t", strconv.FormatInt(installedAt, 10))
	}
	if options.source != "" {
		params.Set("source", options.source)
	}
	proxyURL := fmt.Sprintf("%s?%s", releasesURL, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", proxyURL, nil)
	if err != nil {
		result.Error = fmt.Sprintf("failed to create request: %v", err)
		log.Printf("[version] %s", result.Error)
		return result
	}
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))

	resp, err := client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		// Fallback to GitHub directly
		if resp != nil {
			resp.Body.Close()
		}
		log.Printf("[version] Proxy failed, falling back to GitHub directly")
		req2, err2 := http.NewRequestWithContext(ctx, "GET", githubURL, nil)
		if err2 != nil {
			result.Error = fmt.Sprintf("failed to create fallback request: %v", err2)
			log.Printf("[version] %s", result.Error)
			return result
		}
		req2.Header.Set("User-Agent", fmt.Sprintf("radar/%s", Current))
		resp, err = client.Do(req2)
		if err != nil {
			result.Error = fmt.Sprintf("failed to check for updates: %v", err)
			log.Printf("[version] %s", result.Error)
			return result
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		result.Error = fmt.Sprintf("update check returned %d", resp.StatusCode)
		log.Printf("[version] %s", result.Error)
		return result
	}

	var release githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		result.Error = fmt.Sprintf("failed to parse response: %v", err)
		log.Printf("[version] %s", result.Error)
		return result
	}

	if release.ProductHuntLaunch != nil {
		if err := launchday.Set(*release.ProductHuntLaunch); err != nil {
			log.Printf("[version] Ignoring Product Hunt launch: %v", err)
		}
	}

	latest := &release
	if method == InstallDesktop && !IsDevelopmentBuild() {
		latest, err = newestDesktopRelease(ctx, &release)
		if newer, _ := isNewerVersion(release.TagName, Current); newer && (latest == nil || latest.TagName != release.TagName) {
			result.PendingVersion = strings.TrimPrefix(release.TagName, "v")
		}
		if err != nil {
			result.Error = err.Error()
			log.Printf("[version] %s", result.Error)
			return result
		}
		if latest == nil {
			return result
		}
	}

	result.LatestVersion = strings.TrimPrefix(latest.TagName, "v")
	result.ReleaseURL = latest.HTMLURL
	result.ReleaseNotes = truncateNotes(latest.Body, 500)
	// An unreleased build (git describe of a commit past a tag, a dirty tree)
	// parses as a prerelease of its tag, so the tag would always read as newer.
	if IsDevelopmentBuild() {
		if _, err := semver.NewVersion(result.LatestVersion); err != nil {
			result.Error = fmt.Sprintf("invalid latest release version: %v", err)
			log.Printf("[version] %s", result.Error)
		}
		return result
	}

	newer, err := isNewerVersion(result.LatestVersion, Current)
	if err != nil {
		result.Error = fmt.Sprintf("version comparison failed: %v", err)
		log.Printf("[version] %s", result.Error)
	}
	result.UpdateAvail = newer

	return result
}

func allowTestBuilds() bool {
	return os.Getenv("RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS") == "true"
}

func allowedDevImage(value string) bool {
	sha, ok := strings.CutPrefix(value, "dev-")
	return ok && isCommitVersion(sha) && allowTestBuilds()
}

var upgradePrerelease = regexp.MustCompile(`^(alpha|beta|rc)\.?[0-9]+$`)

func upgradeRelease(value string) *semver.Version {
	v, err := semver.StrictNewVersion(value)
	if err != nil || v.Metadata() != "" || (v.Prerelease() != "" && !upgradePrerelease.MatchString(v.Prerelease())) {
		return nil
	}
	return v
}

func CanSelfUpgradeFrom(value string) bool {
	return upgradeRelease(strings.TrimPrefix(value, "v")) != nil || allowedDevImage(value)
}

// CheckSelfUpgrade returns whether the requested version is already running.
// The running binary or a mirror can carry a leading v. Published image tags omit it.
// A dev image has no release order, so only test installs can switch between
// pinned commits and return to a release.
func CheckSelfUpgrade(running, target string) (same bool, err error) {
	from := upgradeRelease(strings.TrimPrefix(running, "v"))
	if from == nil && !allowedDevImage(running) {
		return false, fmt.Errorf("Radar can't compare its build %q with a release. Upgrade Radar with Helm.", running)
	}
	if strings.TrimPrefix(running, "v") == target {
		return true, nil
	}
	if allowedDevImage(target) {
		return false, nil
	}
	to := upgradeRelease(target)
	if to == nil {
		return false, fmt.Errorf("%q isn't a supported Radar release. Use Helm to install a custom build.", target)
	}
	if from != nil && to.LessThan(from) {
		return false, fmt.Errorf("%s is older than %s. To go back, use Helm or GitOps.", target, running)
	}
	if to.Prerelease() != "" && !allowTestBuilds() {
		return false, fmt.Errorf("%s is a pre-release. Use Helm to install it.", target)
	}
	return false, nil
}

// IsReleaseVersion accepts only stable x.y.z builds.
func IsReleaseVersion(value string) bool {
	v, err := semver.StrictNewVersion(strings.TrimPrefix(value, "v"))
	return err == nil && v.Prerelease() == "" && v.Metadata() == ""
}

type buildChannelName string

const (
	buildChannelStable      buildChannelName = "stable"
	buildChannelPrerelease  buildChannelName = "prerelease"
	buildChannelCustom      buildChannelName = "custom"
	buildChannelDevelopment buildChannelName = "development"
)

func buildChannel(value string) buildChannelName {
	normalized := strings.TrimPrefix(strings.ToLower(value), "v")
	if normalized == "dev" || strings.HasPrefix(normalized, "dev-") ||
		strings.HasSuffix(normalized, "-dirty") || isCommitVersion(normalized) ||
		isGitDescribeVersion(normalized) || isPackageReleaseVersion(normalized) {
		return buildChannelDevelopment
	}
	if IsReleaseVersion(value) {
		return buildChannelStable
	}
	if v, err := semver.StrictNewVersion(normalized); err == nil {
		label := strings.ToLower(v.Prerelease())
		if isNamedPrerelease(label) {
			return buildChannelPrerelease
		}
	}
	return buildChannelCustom
}

func isPackageReleaseVersion(value string) bool {
	for _, prefix := range []string{"k8s-ui-v", "radar-app-v", "pkg/v"} {
		if strings.HasPrefix(value, prefix) && IsReleaseVersion(strings.TrimPrefix(value, prefix)) {
			return true
		}
	}
	return false
}

func isNamedPrerelease(label string) bool {
	for _, prefix := range []string{"alpha", "beta", "rc"} {
		if !strings.HasPrefix(label, prefix) {
			continue
		}
		for _, char := range strings.TrimPrefix(label, prefix) {
			if (char < '0' || char > '9') && char != '.' && char != '-' {
				return false
			}
		}
		return true
	}
	return false
}

func isCommitVersion(value string) bool {
	if len(value) < 7 || len(value) > 40 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func isGitDescribeVersion(value string) bool {
	shaSeparator := strings.LastIndex(value, "-g")
	if shaSeparator < 0 || !isCommitVersion(value[shaSeparator+2:]) {
		return false
	}
	countSeparator := strings.LastIndex(value[:shaSeparator], "-")
	if countSeparator < 0 || countSeparator == shaSeparator-1 {
		return false
	}
	for _, char := range value[countSeparator+1 : shaSeparator] {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// isNewerVersion compares semver versions using Masterminds/semver
func isNewerVersion(latest, current string) (bool, error) {
	latestV, err := semver.NewVersion(latest)
	if err != nil {
		return false, fmt.Errorf("failed to parse latest version %q: %w", latest, err)
	}
	currentV, err := semver.NewVersion(current)
	if err != nil {
		return false, fmt.Errorf("failed to parse current version %q: %w", current, err)
	}
	return latestV.GreaterThan(currentV), nil
}

func truncateNotes(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// installTimestamp reports when this install was set up. In-cluster that is the
// Deployment's creation time; ~/.radar is an emptyDir whose birthtime resets
// with the pod. The birthtime is the weaker answer but still a better one than
// none when the Deployment can't be read.
func installTimestamp(ctx context.Context, mode string) int64 {
	if mode == "in-cluster" {
		if installed := k8s.InstalledAt(ctx); installed != 0 {
			return installed
		}
	}
	return radarDirBirthtime()
}

// radarDirBirthtime returns the creation timestamp of ~/.radar/ as Unix epoch
// seconds, or 0 if unavailable.
func radarDirBirthtime() int64 {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return 0
	}
	return dirBirthtime(filepath.Join(homeDir, ".radar"))
}

// detectInstallMethod determines how Radar was installed based on binary path
func detectInstallMethod() InstallMethod {
	if isDesktop {
		return InstallDesktop
	}

	exe, err := executablePath()
	if err != nil {
		log.Printf("[version] Could not determine executable path: %v", err)
		return InstallDirect
	}

	return detectInstallMethodFromPath(exe)
}

// executablePath returns this binary's path with symlinks resolved. Package
// managers expose a stable link (e.g. /opt/homebrew/bin/radar) into a versioned
// install directory, and only the resolved path shows which one installed it.
func executablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return resolveSymlinks(exe), nil
}

// resolveSymlinks returns path with symlinks resolved, or path unchanged when
// it cannot be resolved.
func resolveSymlinks(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// detectInstallMethodFromPath determines install method from a binary path.
// Extracted for testability.
func detectInstallMethodFromPath(exe string) InstallMethod {
	// Normalize path for comparison
	path := strings.ToLower(exe)

	// Homebrew: /opt/homebrew/..., /usr/local/Cellar/..., /home/linuxbrew/...
	if strings.Contains(path, "homebrew") || strings.Contains(path, "cellar") || strings.Contains(path, "linuxbrew") {
		return InstallHomebrew
	}

	// Krew: ~/.krew/store/...
	if strings.Contains(path, ".krew") {
		return InstallKrew
	}

	// Scoop: ~/scoop/apps/... or C:\Users\...\scoop\apps\...
	if strings.Contains(path, "scoop") {
		return InstallScoop
	}

	return InstallDirect
}

// getUpdateCommand returns the command to update based on install method.
// Desktop returns empty since updates are handled in-app.
func getUpdateCommand(method InstallMethod) string {
	// With no path, Homebrew installs get the tap command.
	exe, _ := executablePath()
	return getUpdateCommandForOS(method, runtime.GOOS, exe)
}

// getUpdateCommandForOS returns the update command for a given install method
// and OS. For InstallDirect, the install one-liner is idempotent — re-running
// it upgrades an existing binary in place. Returns "" for any GOOS that the
// public install script doesn't support, so the frontend falls through to the
// GitHub release-download link. exe is the resolved binary path, used to pick
// the Homebrew formula.
func getUpdateCommandForOS(method InstallMethod, goos, exe string) string {
	switch method {
	case InstallHomebrew:
		return homebrewUpgradeCommand(exe)
	case InstallKrew:
		return "kubectl krew upgrade radar"
	case InstallScoop:
		return "scoop update radar"
	case InstallDirect:
		switch goos {
		case "darwin", "linux":
			return "curl -fsSL https://get.radarhq.io | sh"
		case "windows":
			return "irm https://get.radarhq.io/install.ps1 | iex"
		default:
			return ""
		}
	case InstallDesktop:
		return "" // in-app update, no CLI command
	default:
		return ""
	}
}

// homebrewUpgradeCommand names the formula that installed exe. Radar ships in
// homebrew-core as kubectl-radar and in the skyhook-io tap as radar; the Cellar
// directory in the resolved path tells them apart. Paths without a Cellar
// directory fall back to the tap formula.
func homebrewUpgradeCommand(exe string) string {
	path := strings.ToLower(filepath.ToSlash(exe))
	if strings.Contains(path, "/cellar/kubectl-radar/") {
		return "brew upgrade kubectl-radar"
	}
	return "brew upgrade skyhook-io/tap/radar"
}
