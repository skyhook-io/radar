package helm

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/helmhistory"
	"github.com/skyhook-io/radar/pkg/redaction"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/cli"
	"helm.sh/helm/v3/pkg/kube"
	"helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/releaseutil"
	"helm.sh/helm/v3/pkg/repo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

const (
	releaseHistoryMax        = 256
	releaseListMaxOperations = 3
)

// Repository credentials may also appear in URL paths, so hide the whole URL.
var repositoryRefreshErrorURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"<>]*`)

// HTTP client for ArtifactHub requests
var httpClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("stopped after 10 redirects")
		}
		if !sameHTTPOrigin(via[0].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		return nil
	},
	Timeout: 30 * time.Second,
}

// Client provides access to Helm releases
type Client struct {
	*repositorySettings
	conn       *k8s.Connection
	restConfig *rest.Config
	uninstall  *UninstallMemo
}

type repositorySettings struct {
	mu           sync.RWMutex
	settings     *cli.EnvSettings
	uninstallFor func(*k8s.Connection) *UninstallMemo
	// chartPathLocator is a test seam for chart transport. Production callers
	// leave it nil and use locateChartPath, which wires Helm's registry client
	// for OCI references.
	chartPathLocator func(*action.Configuration, string, string) (string, error)
	// ociTags is a test seam for OCI tag listing; production uses the registry client.
	ociTags ociTagLister
	// listings shares recent classic-index downloads between version listings.
	listings recentIndexes
}

var (
	globalClient *Client
	clientOnce   sync.Once
)

// ensureHelmWritablePaths sets HELM_CACHE_HOME, HELM_CONFIG_HOME, and HELM_DATA_HOME
// to writable /tmp paths when the default home directory is not writable (e.g.
// readOnlyRootFilesystem containers). On local machines this is a no-op since the
// home directory is writable and the Helm SDK uses its normal XDG-based defaults.
// Must be called BEFORE cli.New(), which reads these env vars at init time.
func ensureHelmWritablePaths() {
	// If all env vars are already set explicitly, nothing to do
	if os.Getenv("HELM_CACHE_HOME") != "" && os.Getenv("HELM_CONFIG_HOME") != "" && os.Getenv("HELM_DATA_HOME") != "" {
		return
	}

	// Check if the home directory is writable by attempting to create a temp file
	homeDir, err := os.UserHomeDir()
	if err != nil || !isDirWritable(homeDir) {
		defaults := map[string]string{
			"HELM_CACHE_HOME":  "/tmp/helm/cache",
			"HELM_CONFIG_HOME": "/tmp/helm/config",
			"HELM_DATA_HOME":   "/tmp/helm/data",
		}
		for key, val := range defaults {
			if os.Getenv(key) == "" {
				os.Setenv(key, val)
			}
		}
		log.Printf("[helm] Home directory not writable, using /tmp/helm for Helm SDK paths")
	}
}

// isDirWritable checks if a directory is writable by creating and removing a temp file.
func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".helm-write-test-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// Initialize sets up the global Helm client
func Initialize(uninstallFor func(*k8s.Connection) *UninstallMemo) {
	clientOnce.Do(func() {
		ensureHelmWritablePaths()
		settings := cli.New()
		globalClient = &Client{repositorySettings: &repositorySettings{settings: settings, uninstallFor: uninstallFor}}
		log.Printf("Helm client initialized (cache=%s, config=%s, data=%s)",
			settings.RepositoryCache, settings.RepositoryConfig, settings.PluginsDirectory)
	})
}

// InitializeWithRESTConfig sets up the global Helm client to operate against an
// explicit rest.Config. Used by the CLI install driver, which resolves the
// target cluster itself (before Radar's k8s singleton is initialized) — this
// guarantees Helm targets the SAME cluster the caller's kube client does, rather
// than falling through to a possibly-divergent kubeconfig current-context.
func InitializeWithRESTConfig(restCfg *rest.Config) error {
	clientOnce.Do(func() {
		ensureHelmWritablePaths()
		globalClient = &Client{
			repositorySettings: &repositorySettings{settings: cli.New()},
			restConfig:         restCfg,
			uninstall:          NewUninstallMemo(),
		}
	})
	return nil
}

// GetClient captures the request's connection while sharing the process's
// repository settings and index. It returns the global client directly if it
// was initialized with an explicit REST config. It returns nil before
// initialization or if the connection has neither a REST config nor a client.
func GetClient(ctx context.Context) *Client {
	if globalClient == nil {
		return nil
	}
	if globalClient.restConfig != nil {
		return globalClient
	}
	conn := k8s.BoundOrCurrent(ctx)
	if conn.Config() == nil && conn.Client() == nil {
		return nil
	}
	return globalClient.forConnection(conn)
}

func (c *Client) forConnection(conn *k8s.Connection) *Client {
	var memo *UninstallMemo
	if c.repositorySettings != nil && c.uninstallFor != nil {
		memo = c.uninstallFor(conn)
	}
	return &Client{repositorySettings: c.repositorySettings, conn: conn, uninstall: memo}
}

func (c *Client) memo() *UninstallMemo {
	if c.uninstall != nil {
		return c.uninstall
	}
	return NewUninstallMemo()
}

func (c *Client) capture(ctx context.Context) (*Client, context.Context) {
	if c.restConfig != nil {
		return c, k8s.WithConnection(ctx, nil)
	}
	if conn := k8s.ConnectionFrom(ctx); conn != nil {
		if c.conn == conn {
			return c, ctx
		}
		return c.forConnection(conn), ctx
	}
	if c.conn != nil {
		return c, k8s.WithConnection(ctx, c.conn)
	}
	ctx = k8s.CaptureConnection(ctx)
	return c.forConnection(k8s.ConnectionFrom(ctx)), ctx
}

func (c *Client) config() *rest.Config {
	if c.restConfig != nil {
		return c.restConfig
	}
	return c.conn.Config()
}

// NewStandaloneClient returns a Helm client bound to an explicit rest.Config,
// independent of the process-global client. Every action configuration it
// builds targets exactly this config, so
// a later kubeconfig context switch in the host process cannot retarget its
// writes — the property the Cloud install flow depends on while a prepared
// install waits for Hub approval.
func NewStandaloneClient(restCfg *rest.Config) *Client {
	ensureHelmWritablePaths()
	return &Client{
		repositorySettings: &repositorySettings{settings: cli.New()},
		restConfig:         rest.CopyConfig(restCfg),
	}
}

// getActionConfig creates a new action configuration for the given namespace
func (c *Client) getActionConfig(namespace string) (*action.Configuration, error) {
	return c.getActionConfigForUser(namespace, nil)
}

// getActionConfigForUser creates an action configuration with K8s impersonation set.
// Used for write operations when auth is enabled.
func (c *Client) getActionConfigForUser(namespace string, user *pkgauth.User) (*action.Configuration, error) {
	return c.actionConfigForRequest(context.Background(), namespace, user)
}

// actionConfigForRequest is getActionConfigForUser for a request that
// records Radar's impersonation refusals in ctx.
func (c *Client) actionConfigForRequest(ctx context.Context, namespace string, user *pkgauth.User) (*action.Configuration, error) {
	if err := k8s.ImpersonationBlockError(ctx, user); err != nil {
		return nil, err
	}
	cfg := c.config()
	if cfg == nil {
		return nil, fmt.Errorf("helm: no resolved rest.Config available")
	}
	getter := newRESTConfigGetter(cfg, namespace, user)
	getter.bindRefusals = func(cfg *rest.Config) *rest.Config { return k8s.BindImpersonationRefusals(ctx, cfg) }
	return initActionConfig(getter, namespace, user)
}

func (c *Client) actionConfigForWrite(ctx context.Context, namespace string) (*action.Configuration, error) {
	c, _ = c.capture(ctx)
	return c.actionConfigForRequest(ctx, namespace, pkgauth.UserFromContext(ctx))
}

// initActionConfig builds an action configuration whose release storage is
// Helm's Secrets. With Secret collection turned off it refuses Radar's own
// identities, since every action reads that storage.
func initActionConfig(getter genericclioptions.RESTClientGetter, namespace string, user *pkgauth.User) (*action.Configuration, error) {
	if k8s.OwnSecretReadBlocked(user) {
		return nil, k8s.ErrSecretCollectionDisabled
	}
	actionConfig := new(action.Configuration)
	if err := actionConfig.Init(getter, namespace, "secrets", log.Printf); err != nil {
		if user != nil {
			return nil, fmt.Errorf("failed to initialize helm action config for user %s: %w", user.Username, err)
		}
		return nil, fmt.Errorf("failed to initialize helm action config: %w", err)
	}

	return actionConfig, nil
}

// GetActionConfig returns an action configuration for the given namespace.
// Exported for use by handlers that need to pass user-specific configs.
func (c *Client) GetActionConfig(namespace string) (*action.Configuration, error) {
	return c.getActionConfig(namespace)
}

// GetActionConfigForUser returns an action configuration with K8s impersonation.
// Exported for use by handlers that need to pass user-specific configs.
func (c *Client) GetActionConfigForUser(namespace string, user *pkgauth.User) (*action.Configuration, error) {
	return c.getActionConfigForUser(namespace, user)
}

// ListReleasesAsUser is ListReleases with K8s impersonation.
// When username is empty, falls back to the ServiceAccount identity (same
// behavior as ListReleases).
func (c *Client) ListReleasesAsUser(ctx context.Context, namespace string, user *pkgauth.User, access StatusAccess) ([]HelmRelease, error) {
	c, ctx = c.capture(ctx)
	if user == nil {
		return c.ListReleases(ctx, namespace, access)
	}
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return nil, err
	}
	return c.listReleasesWith(ctx, actionConfig, namespace, user, access)
}

// ListReleases returns all Helm releases, optionally filtered by namespace
func (c *Client) ListReleases(ctx context.Context, namespace string, access StatusAccess) ([]HelmRelease, error) {
	c, ctx = c.capture(ctx)
	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return nil, err
	}
	return c.listReleasesWith(ctx, actionConfig, namespace, nil, access)
}

// ListReleasesAcrossNamespaces lists releases for an explicit set of namespaces
// and merges the results. A nil slice means "cluster-wide" (a single
// AllNamespaces list). Callers pass the identity's accessible namespaces instead
// of nil when it can't list secrets cluster-wide, so namespace-restricted users
// and ServiceAccounts read Helm without a cluster-scoped `list secrets` (403).
// Per-namespace lists are disjoint, so the merge can't duplicate a release.
//
// The accessible-namespace set is discovered from pod/deployment access, which
// doesn't imply secrets access (Helm storage is Secrets) — a namespace where the
// caller is bound to e.g. `view` denies the read. Those forbidden namespaces are
// skipped so one of them doesn't blank releases the caller CAN see. Only when
// every namespace is forbidden is the 403 surfaced, so the UI still shows
// "Access Restricted" rather than a misleading empty list.
func (c *Client) ListReleasesAcrossNamespaces(ctx context.Context, namespaces []string, user *pkgauth.User, access StatusAccess) ([]HelmRelease, error) {
	c, ctx = c.capture(ctx)
	namespaces, _ = ceilingStorageScope(ctx, namespaces, user)
	if namespaces != nil && len(namespaces) == 0 {
		return []HelmRelease{}, nil
	}
	client, err := c.storageClient(user)
	if err != nil {
		return nil, err
	}
	return c.memo().listReleasesAcrossNamespacesWithClient(ctx, client, namespaces, true, access)
}

// ListReleasesRecordingAccess is ListReleasesAcrossNamespaces that also says
// which namespaces' storage was read and which the caller was refused, rather
// than skipping refused namespaces silently. A refusal everywhere is a result
// here (nothing read, something denied), not an error. A cluster-wide read
// (nil namespaces) reports itself as "" in read or denied.
func (c *Client) ListReleasesRecordingAccess(ctx context.Context, namespaces []string, user *pkgauth.User, access StatusAccess) (rows []HelmRelease, read, denied []string, err error) {
	c, ctx = c.capture(ctx)
	if namespaces != nil && len(namespaces) == 0 {
		return []HelmRelease{}, nil, nil, nil
	}
	client, err := c.storageClient(user)
	if err != nil {
		return nil, nil, nil, err
	}
	namespaces, refused := ceilingStorageScope(ctx, namespaces, user)
	rows, read, denied, err = c.memo().listReleasesRecordingAccess(ctx, client, namespaces, access)
	return rows, read, append(denied, refused...), err
}

// ceilingStorageScope narrows a cluster-wide read of release storage under
// constrained impersonation. The ceiling grants Secrets per namespace, so a
// cluster-wide list as the person is refused even for a cluster admin: read
// the namespaces the ceiling allows, or whose check failed so Kubernetes
// decides, and return the refused ones without sending them. With nothing to
// read it keeps the cluster-wide read, whose refusal carries Radar's reason.
var splitSecretListsByCeiling = func(ctx context.Context) (allowed, refused, unchecked []string) {
	all := slices.Sorted(slices.Values(k8s.BoundOrCurrent(ctx).AllNamespaceNames()))
	return k8s.PartitionNamespacesByCeiling(ctx, "", "secrets", "list", all)
}

func ceilingStorageScope(ctx context.Context, namespaces []string, user *pkgauth.User) (scope, refused []string) {
	if namespaces != nil || user == nil || !pkgauth.ConstrainedImpersonation() {
		return namespaces, nil
	}
	allowed, refused, unchecked := splitSecretListsByCeiling(ctx)
	scope = append(allowed, unchecked...)
	if len(scope) == 0 {
		return nil, nil
	}
	slices.Sort(scope)
	return scope, refused
}

func (m *UninstallMemo) listReleasesAcrossNamespacesWithClient(ctx context.Context, client kubernetes.Interface, namespaces []string, includeResourceHealth bool, access StatusAccess) ([]HelmRelease, error) {
	rows, err := m.listReleaseRows(ctx, namespaces, includeResourceHealth, access, false, ReleaseReadDeniedForCaller, func(ctx context.Context, namespace string) (*helmReleaseStorageSnapshot, error) {
		return helmReleaseStorageSnapshotWithClient(ctx, client, namespace)
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// PartialReadError reports the release storage namespaces whose read failed
// while other namespaces were read. The releases returned with it come from
// those other namespaces.
type PartialReadError struct {
	Namespaces []string
	// Err is the first failure; Errs holds every failure, so callers can tell
	// whether the namespaces failed for one reason or several.
	Err  error
	Errs []error
}

func (e *PartialReadError) Error() string {
	return fmt.Sprintf("failed to read Helm releases in %d namespace(s) (%s): %v", len(e.Namespaces), strings.Join(e.Namespaces, ", "), e.Err)
}

func (e *PartialReadError) Unwrap() error { return e.Err }

// listReleaseRows reads one storage snapshot per namespace scope (nil means
// one cluster-wide read) and builds a row for each release in it. A namespace
// whose read fails with an error that denied matches is skipped. Any other
// failure fails the whole read, unless keepGoing is set: then the remaining
// namespaces are still read, and when at least one namespace was read the
// rows come back with a *PartialReadError naming the namespaces that failed.
func (m *UninstallMemo) listReleaseRows(ctx context.Context, namespaces []string, includeResourceHealth bool, access StatusAccess, keepGoing bool, denied func(error) bool, read func(context.Context, string) (*helmReleaseStorageSnapshot, error)) ([]HelmRelease, error) {
	scopes := namespaces
	if scopes == nil {
		scopes = []string{""}
	}
	fluxMap := fluxHelmReleaseMap(ctx, k8s.ConnectionFrom(ctx))
	k3sMap := k3sHelmChartMap(ctx, k8s.ConnectionFrom(ctx))
	all := make([]HelmRelease, 0)
	// Health is added once every scope is read, so the caller's access is
	// checked once for the objects of every release; rels[i] is all[i]'s.
	var rels []*release.Release
	var lastForbidden, firstFailure error
	var failed, deniedScopes []string
	var failures, denials []error
	authorized := false
	for index, ns := range scopes {
		if err := ctx.Err(); err != nil {
			if !keepGoing || !authorized {
				return nil, err
			}
			failed = append(failed, scopes[index:]...)
			failures = append(failures, err)
			if firstFailure == nil {
				firstFailure = err
			}
			break
		}
		snapshot, err := read(ctx, ns)
		if err == nil {
			var rows []HelmRelease
			rows, err = m.helmReleaseRowsFromStorageSnapshot(ctx, snapshot, fluxMap, k3sMap, access)
			if err == nil {
				authorized = true
				all = append(all, rows...)
				rels = append(rels, snapshot.latest...)
				continue
			}
		}
		if denied(err) {
			// When nothing was read, a denial someone can act on speaks for the
			// whole over Radar's refusal in its own namespace, which is expected.
			if lastForbidden == nil || !k8s.IsBlockedRefusal(err.Error()) {
				lastForbidden = err
			}
			deniedScopes = append(deniedScopes, ns)
			denials = append(denials, err)
			continue
		}
		if !keepGoing {
			return nil, err
		}
		failed = append(failed, ns)
		failures = append(failures, err)
		if firstFailure == nil {
			firstFailure = err
		}
	}
	if includeResourceHealth {
		addReleasesHealth(k8s.ConnectionFrom(ctx), all, rels, access)
	}
	// With keepGoing, a namespace the caller was denied is part of the answer
	// once another was read: those releases weren't checked, and a caller that
	// sees them elsewhere must be told.
	if keepGoing && authorized && len(deniedScopes) > 0 {
		failed = append(failed, deniedScopes...)
		failures = append(failures, denials...)
		if firstFailure == nil {
			firstFailure = denials[0]
		}
	}
	if firstFailure != nil {
		if !authorized {
			return nil, firstFailure
		}
		sortHelmReleases(all)
		return all, &PartialReadError{Namespaces: failed, Err: firstFailure, Errs: failures}
	}
	if !authorized && lastForbidden != nil {
		return nil, lastForbidden
	}
	sortHelmReleases(all)
	return all, nil
}

func sortHelmReleases(releases []HelmRelease) {
	sort.Slice(releases, func(i, j int) bool {
		if releases[i].Namespace != releases[j].Namespace {
			return releases[i].Namespace < releases[j].Namespace
		}
		return releases[i].Name < releases[j].Name
	})
}

// ListManifestResourcesAcrossNamespaces returns resource declarations from the
// latest stored manifest of each visible Helm release. It follows the same
// namespace and impersonation rules as ListReleasesAcrossNamespaces.
// ceilingRefused is the subset of unavailable that Radar's constrained
// impersonation ceiling refused, rather than the person's own access or a
// failure; a cluster-wide read reports its refusal through err.
func (c *Client) ListManifestResourcesAcrossNamespaces(ctx context.Context, namespaces []string, user *pkgauth.User) (resources []ReleaseManifestResource, unavailable, ceilingRefused []string, parseErrors int, err error) {
	c, ctx = c.capture(ctx)
	namespaces, ceilingRefused = ceilingStorageScope(ctx, namespaces, user)
	unavailable = slices.Clone(ceilingRefused)
	if namespaces == nil {
		resources, parseErrors, err := c.listManifestResourcesAsUser(ctx, "", user)
		if err == nil {
			unavailable = k8s.BlockedSecretNamespaces(user, "", "secrets")
		}
		return resources, unavailable, nil, parseErrors, err
	}
	all := []ReleaseManifestResource{}
	var firstError error
	for index, namespace := range namespaces {
		if err := ctx.Err(); err != nil {
			unavailable = append(unavailable, namespaces[index:]...)
			return all, unavailable, ceilingRefused, parseErrors, err
		}
		resources, namespaceParseErrors, err := c.listManifestResourcesAsUser(ctx, namespace, user)
		parseErrors += namespaceParseErrors
		if err != nil {
			unavailable = append(unavailable, namespace)
			if code, _, _ := k8s.RadarRefusal(err); code == k8s.ErrorCodeRadarCeiling {
				ceilingRefused = append(ceilingRefused, namespace)
			}
			if IsForbiddenError(err) {
				continue
			}
			if firstError == nil {
				firstError = err
			}
			continue
		}
		all = append(all, resources...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].ReleaseNamespace != all[j].ReleaseNamespace {
			return all[i].ReleaseNamespace < all[j].ReleaseNamespace
		}
		if all[i].ReleaseName != all[j].ReleaseName {
			return all[i].ReleaseName < all[j].ReleaseName
		}
		return resourceRefKey(ResourceRef{
			Kind: all[i].Resource.Kind, APIVersion: all[i].Resource.APIVersion,
			Name: all[i].Resource.Name, Namespace: all[i].Resource.Namespace,
		}) < resourceRefKey(ResourceRef{
			Kind: all[j].Resource.Kind, APIVersion: all[j].Resource.APIVersion,
			Name: all[j].Resource.Name, Namespace: all[j].Resource.Namespace,
		})
	})
	return all, unavailable, ceilingRefused, parseErrors, firstError
}

func (c *Client) listManifestResourcesAsUser(ctx context.Context, namespace string, user *pkgauth.User) ([]ReleaseManifestResource, int, error) {
	var actionConfig *action.Configuration
	var err error
	if user == nil {
		actionConfig, err = c.getActionConfig(namespace)
	} else {
		actionConfig, err = c.actionConfigForRequest(ctx, namespace, user)
	}
	if err != nil {
		return nil, 0, err
	}
	if err := actionConfig.KubeClient.IsReachable(); err != nil {
		return nil, 0, fmt.Errorf("failed to inspect helm manifests: %w", err)
	}
	client, err := c.storageClient(user)
	if err != nil {
		return nil, 0, err
	}
	snapshot, err := helmReleaseStorageSnapshotWithClient(ctx, client, namespace)
	if err != nil {
		return nil, 0, err
	}
	resources := []ReleaseManifestResource{}
	parseErrors := 0
	for _, rel := range snapshot.latest {
		if err := ctx.Err(); err != nil {
			return resources, parseErrors, err
		}
		if rel == nil {
			continue
		}
		rendered, errors := parseManifestResourceObjects(c.conn, rel.Manifest, rel.Namespace)
		parseErrors += errors
		for _, resource := range rendered {
			resources = append(resources, ReleaseManifestResource{
				ReleaseName: rel.Name, ReleaseNamespace: rel.Namespace,
				Resource: OwnedResource{Kind: resource.Ref.Kind, APIVersion: resource.Ref.APIVersion, Name: resource.Ref.Name, Namespace: resource.Ref.Namespace},
				Object:   resource.Object,
			})
		}
	}
	return resources, parseErrors, nil
}

func (c *Client) listReleasesWith(ctx context.Context, actionConfig *action.Configuration, namespace string, user *pkgauth.User, access StatusAccess) ([]HelmRelease, error) {
	if err := actionConfig.KubeClient.IsReachable(); err != nil {
		return nil, fmt.Errorf("failed to list helm releases: %w", err)
	}

	client, err := c.storageClient(user)
	if err != nil {
		return nil, err
	}
	return c.memo().listReleasesAcrossNamespacesWithClient(ctx, client, []string{namespace}, true, access)
}

func (m *UninstallMemo) helmReleaseRowsFromStorageSnapshot(ctx context.Context, snapshot *helmReleaseStorageSnapshot, fluxMap map[string]string, k3sMap map[string]k3sOwner, access StatusAccess) ([]HelmRelease, error) {
	if snapshot == nil {
		return nil, nil
	}
	result := make([]HelmRelease, 0, len(snapshot.latest))
	for _, rel := range snapshot.latest {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		storageNs := snapshot.storageNamespaces[releaseStorageKey(rel)]
		hr := toHelmReleaseSummary(rel, storageNs)
		// Match against the release's *actual* storage namespace (the
		// un-normalized value), since toHelmRelease zeroes StorageNamespace
		// when it equals Namespace for compactness.
		effectiveStorage := storageNs
		if effectiveStorage == "" {
			effectiveStorage = rel.Namespace
		}
		historyKey := releaseHistoryKey(rel)
		analysis := m.analyzeReleaseHistory(effectiveStorage, rel.Name, rel.Version, snapshot.histories[historyKey], helmhistory.Options{MaxOperations: releaseListMaxOperations})
		hr.LastOperation = analysis.LastOperation
		hr.Operations = analysis.Operations
		hr.ManagedByFlux, hr.ManagedByFluxHelmRelease = scopedFluxOwnership(k8s.ConnectionFrom(ctx).Discovery(), rel.Name, effectiveStorage, fluxMap, access)
		hr.Controller, hr.ManagedByK3s = scopedReleaseController(k8s.ConnectionFrom(ctx).Discovery(), hr.ManagedByFlux, hr.ManagedByFluxHelmRelease, k3sMap[effectiveStorage+"/"+rel.Name], access)
		result = append(result, hr)
	}
	return result, nil
}

// GetReleaseAsUser is GetRelease with K8s impersonation.
// When username is empty, falls back to the ServiceAccount identity.
func (c *Client) GetReleaseAsUser(ctx context.Context, namespace, name string, user *pkgauth.User, access StatusAccess) (*HelmReleaseDetail, error) {
	c, ctx = c.capture(ctx)
	if user == nil {
		return c.GetRelease(ctx, namespace, name, access)
	}
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return nil, err
	}
	return c.memo().getReleaseWith(ctx, c.conn, actionConfig, namespace, name, access)
}

// GetRelease returns details for a specific release. Its resources carry live
// status only where access allows; see StatusAccess.
func (c *Client) GetRelease(ctx context.Context, namespace, name string, access StatusAccess) (*HelmReleaseDetail, error) {
	c, ctx = c.capture(ctx)
	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return nil, err
	}
	return c.memo().getReleaseWith(ctx, c.conn, actionConfig, namespace, name, access)
}

func (m *UninstallMemo) getReleaseWith(ctx context.Context, conn *k8s.Connection, actionConfig *action.Configuration, namespace, name string, access StatusAccess) (*HelmReleaseDetail, error) {
	// Get the latest release
	getAction := action.NewGet(actionConfig)
	rel, err := getAction.Run(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get helm release %s/%s: %w", namespace, name, err)
	}

	if rel.Chart == nil || rel.Chart.Metadata == nil || rel.Info == nil {
		return nil, fmt.Errorf("release has no usable stored chart or status; ask an operator to recover it")
	}

	// Get release history
	historyAction := action.NewHistory(actionConfig)
	historyAction.Max = releaseHistoryMax
	history, err := historyAction.Run(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get helm release history: %w", err)
	}

	// Convert history
	revisions := make([]HelmRevision, 0, len(history))
	for _, h := range history {
		if revision, ok := toHelmRevision(h); ok {
			revisions = append(revisions, revision)
		}
	}

	// Sort by revision descending (newest first)
	sort.Slice(revisions, func(i, j int) bool {
		return revisions[i].Revision > revisions[j].Revision
	})
	effectiveStorage := namespace
	if effectiveStorage == "" {
		effectiveStorage = rel.Namespace
	}
	analysis := m.analyzeReleaseHistory(effectiveStorage, rel.Name, rel.Version, revisions, helmhistory.Options{})

	resources := parseManifestResources(conn, rel.Manifest, rel.Namespace)
	health, issue, summary := readReleaseStatus(conn, resources, access)

	// Extract hooks
	hooks := extractHooks(conn, rel)
	hookDiagnostics := extractHookDiagnostics(hooks)

	// Extract README from chart files
	readme := extractReadme(rel)

	// Extract dependencies
	dependencies := extractDependencies(rel)

	managedByFlux, fluxReference := scopedFluxOwnership(conn.Discovery(), rel.Name, effectiveStorage, fluxHelmReleaseMap(ctx, conn), access)
	k3s := k3sHelmChartMap(ctx, conn)[effectiveStorage+"/"+rel.Name]
	controller, managedByK3s := scopedReleaseController(conn.Discovery(), managedByFlux, fluxReference, k3s, access)

	detail := &HelmReleaseDetail{
		Name:                     rel.Name,
		Namespace:                rel.Namespace,
		StorageNamespace:         namespace,
		Chart:                    rel.Chart.Metadata.Name,
		ChartVersion:             rel.Chart.Metadata.Version,
		AppVersion:               rel.Chart.Metadata.AppVersion,
		Status:                   rel.Info.Status.String(),
		Revision:                 rel.Version,
		Updated:                  rel.Info.LastDeployed.Time,
		Description:              rel.Info.Description,
		Notes:                    rel.Info.Notes,
		History:                  revisions,
		Resources:                resources,
		ResourceHealth:           health,
		HealthIssue:              issue,
		HealthSummary:            summary,
		StatusUnreadCount:        statusUnreadCount(resources),
		Hooks:                    hooks,
		HookDiagnostics:          hookDiagnostics,
		Readme:                   readme,
		Dependencies:             dependencies,
		LastOperation:            analysis.LastOperation,
		Operations:               analysis.Operations,
		ManagedByFlux:            managedByFlux,
		ManagedByFluxHelmRelease: fluxReference,
		ManagedByK3s:             managedByK3s,
		Controller:               controller,
	}
	detail.OperationInsight = buildOperationInsight(detail)
	detail.SuggestedRollbackRevision = suggestedRollbackRevision(detail, rel, history)
	if detail.StorageNamespace == detail.Namespace {
		detail.StorageNamespace = ""
	}

	return detail, nil
}

// GetManifest returns the rendered manifest for a release at a specific revision
func (c *Client) GetManifest(namespace, name string, revision int) (string, error) {
	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return "", err
	}
	return getManifestWith(actionConfig, name, revision)
}

// GetManifestAsUser is GetManifest with K8s impersonation.
func (c *Client) GetManifestAsUser(ctx context.Context, namespace, name string, revision int, user *pkgauth.User) (string, error) {
	if user == nil {
		return c.GetManifest(namespace, name, revision)
	}
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return "", err
	}
	return getManifestWith(actionConfig, name, revision)
}

func getManifestWith(actionConfig *action.Configuration, name string, revision int) (string, error) {
	getAction := action.NewGet(actionConfig)
	if revision > 0 {
		getAction.Version = revision
	}

	rel, err := getAction.Run(name)
	if err != nil {
		return "", fmt.Errorf("failed to get helm release manifest: %w", err)
	}

	return rel.Manifest, nil
}

// GetValues returns the values for a release
func (c *Client) GetValues(namespace, name string, allValues bool) (*HelmValues, error) {
	return c.GetValuesRevision(namespace, name, allValues, 0)
}

// GetValuesRevision returns the values for a release revision. revision=0 uses the latest.
func (c *Client) GetValuesRevision(namespace, name string, allValues bool, revision int) (*HelmValues, error) {
	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return nil, err
	}
	return getValuesWith(actionConfig, name, allValues, revision)
}

// GetValuesAsUser is GetValues with K8s impersonation.
func (c *Client) GetValuesAsUser(ctx context.Context, namespace, name string, allValues bool, user *pkgauth.User) (*HelmValues, error) {
	return c.GetValuesRevisionAsUser(ctx, namespace, name, allValues, 0, user)
}

// GetValuesRevisionAsUser is GetValuesRevision with K8s impersonation.
func (c *Client) GetValuesRevisionAsUser(ctx context.Context, namespace, name string, allValues bool, revision int, user *pkgauth.User) (*HelmValues, error) {
	if user == nil {
		return c.GetValuesRevision(namespace, name, allValues, revision)
	}
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return nil, err
	}
	return getValuesWith(actionConfig, name, allValues, revision)
}

func getValuesWith(actionConfig *action.Configuration, name string, allValues bool, revision int) (*HelmValues, error) {
	getAction := action.NewGet(actionConfig)
	getAction.Version = revision
	rel, err := getAction.Run(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get helm release values: %w", err)
	}

	userSupplied := rel.Config
	if userSupplied == nil {
		userSupplied = map[string]any{}
	}
	result := &HelmValues{UserSupplied: userSupplied}

	if allValues {
		if rel.Chart == nil || rel.Chart.Metadata == nil {
			return nil, fmt.Errorf("release revision %d has no usable stored chart for computed values", rel.Version)
		}
		computed, err := chartutil.CoalesceValues(rel.Chart, rel.Config)
		if err != nil {
			return nil, fmt.Errorf("failed to compute helm release values: %w", err)
		}
		result.Computed = computed
	}

	return result, nil
}

// GetValuesDiff returns a values diff between two revisions.
func (c *Client) GetValuesDiff(namespace, name string, revision1, revision2 int, allValues bool) (*ValuesDiff, error) {
	return c.getValuesDiff(context.Background(), namespace, name, revision1, revision2, allValues, nil, false)
}

// GetValuesDiffAsUser is GetValuesDiff with K8s impersonation.
func (c *Client) GetValuesDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, allValues bool, user *pkgauth.User) (*ValuesDiff, error) {
	return c.getValuesDiff(ctx, namespace, name, revision1, revision2, allValues, user, false)
}

// GetValuesDiffAsUserRedacted redacts credential values in both revisions before
// diffing for AI callers. The REST/UI diff retains the user's own values.
func (c *Client) GetValuesDiffAsUserRedacted(ctx context.Context, namespace, name string, revision1, revision2 int, allValues bool, user *pkgauth.User) (*ValuesDiff, error) {
	return c.getValuesDiff(ctx, namespace, name, revision1, revision2, allValues, user, true)
}

func (c *Client) getValuesDiff(ctx context.Context, namespace, name string, revision1, revision2 int, allValues bool, user *pkgauth.User, redact bool) (*ValuesDiff, error) {
	values1, err := c.GetValuesRevisionAsUser(ctx, namespace, name, allValues, revision1, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get values for revision %d: %w", revision1, err)
	}
	values2, err := c.GetValuesRevisionAsUser(ctx, namespace, name, allValues, revision2, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get values for revision %d: %w", revision2, err)
	}
	var diff string
	if redact {
		diff, err = computeRedactedValuesDiff(values1, values2, revision1, revision2, allValues)
	} else {
		diff, err = computeValuesDiff(values1, values2, revision1, revision2, allValues)
	}
	if err != nil {
		return nil, err
	}
	return &ValuesDiff{Revision1: revision1, Revision2: revision2, AllValues: allValues, Diff: diff}, nil
}

// GetManifestDiff returns the diff between two revisions
func (c *Client) GetManifestDiff(namespace, name string, revision1, revision2 int) (*ManifestDiff, error) {
	return c.getManifestDiff(context.Background(), namespace, name, revision1, revision2, nil, false)
}

// GetManifestDiffAsUser is GetManifestDiff with K8s impersonation.
func (c *Client) GetManifestDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*ManifestDiff, error) {
	return c.getManifestDiff(ctx, namespace, name, revision1, revision2, user, false)
}

// GetManifestDiffAsUserRedacted is GetManifestDiffAsUser with Secret values
// removed, for callers that hand the diff to an AI model. The REST/UI diff
// stays unredacted: it is the user's own view.
func (c *Client) GetManifestDiffAsUserRedacted(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*ManifestDiff, error) {
	return c.getManifestDiff(ctx, namespace, name, revision1, revision2, user, true)
}

func (c *Client) getManifestDiff(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User, redact bool) (*ManifestDiff, error) {
	manifest1, err := c.GetManifestAsUser(ctx, namespace, name, revision1, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get manifest for revision %d: %w", revision1, err)
	}

	manifest2, err := c.GetManifestAsUser(ctx, namespace, name, revision2, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get manifest for revision %d: %w", revision2, err)
	}

	// Compute unified diff
	var diff string
	if redact {
		diff = computeRedactedManifestDiff(manifest1, manifest2, revision1, revision2)
	} else {
		diff = computeDiff(manifest1, manifest2, revision1, revision2)
	}

	return &ManifestDiff{
		Revision1: revision1,
		Revision2: revision2,
		Diff:      diff,
	}, nil
}

// GetNotesDiff returns a release notes diff between two revisions.
func (c *Client) GetNotesDiff(namespace, name string, revision1, revision2 int) (*NotesDiff, error) {
	return c.getNotesDiff(context.Background(), namespace, name, revision1, revision2, nil, nil)
}

// GetNotesDiffAsUser is GetNotesDiff with K8s impersonation.
func (c *Client) GetNotesDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*NotesDiff, error) {
	return c.getNotesDiff(ctx, namespace, name, revision1, revision2, user, nil)
}

// GetRedactedNotesDiffAsUser masks each revision before adding diff prefixes.
// redact must mask known sensitive values from a notes string; nil is refused.
// It receives raw values, first computed then user-supplied for each revision,
// and must accept already-masked text. A values-read error returns no diff.
func (c *Client) GetRedactedNotesDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User, redact func(string, map[string]any) string) (*NotesDiff, error) {
	if redact == nil {
		return nil, fmt.Errorf("notes redactor is required")
	}
	return c.getNotesDiff(ctx, namespace, name, revision1, revision2, user, redact)
}

func (c *Client) getNotesDiff(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User, redact func(string, map[string]any) string) (*NotesDiff, error) {
	rel1, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision1, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision1, err)
	}
	rel2, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision2, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision2, err)
	}
	notes := []string{releaseNotes(rel1), releaseNotes(rel2)}
	if redact != nil {
		for i, rel := range []*release.Release{rel1, rel2} {
			values, err := c.GetValuesRevisionAsUser(ctx, namespace, name, true, rel.Version, user)
			if err != nil {
				return nil, fmt.Errorf("could not read revision %d values to redact notes: %w", rel.Version, err)
			}
			notes[i] = redact(redact(notes[i], values.Computed), values.UserSupplied)
		}
	}
	return &NotesDiff{Revision1: revision1, Revision2: revision2, Diff: computeDiff(notes[0], notes[1], revision1, revision2)}, nil
}

// computeRedactedManifestDiff diffs two manifests whose secrets are hidden
// first: in a diff, the name above a value that changed stands before the old
// value only. It says so when what differs is not shown.
func computeRedactedManifestDiff(manifest1, manifest2 string, rev1, rev2 int) string {
	clean1, clean2 := markedManifests(manifest1), markedManifests(manifest2)
	diff := hiddenValueMark.ReplaceAllString(computeDiff(clean1, clean2, rev1, rev2), "")
	if clean1 == clean2 && manifest1 != manifest2 {
		diff += "# The manifests differ only in what Radar leaves out, or in their layout.\n"
	}
	return diff
}

// hiddenValueMark follows a hidden value while two texts are compared. It has
// the hash of what it was, so that a changed value is a change.
var hiddenValueMark = regexp.MustCompile("~was-[0-9a-f]{64}~")

// addMark marks shown, which stands for hidden: "[REDACTED]", perhaps in other
// text, or a note such as "[3 lines omitted]".
func addMark(shown string, hidden any) string {
	raw, _ := json.Marshal(hidden)
	mark := fmt.Sprintf("~was-%x~", sha256.Sum256(raw))
	if before, after, ok := strings.Cut(shown, redaction.HiddenValue); ok {
		return before + redaction.HiddenValue + mark + after
	}
	return shown + mark
}

// markHiddenValues marks the values in clean, the redacted copy of raw.
func markHiddenValues(raw, clean any) any {
	switch clean := clean.(type) {
	case map[string]any:
		raw, _ := raw.(map[string]any)
		for name, value := range clean {
			clean[name] = markHiddenValues(raw[name], value)
		}
	case []any:
		raw, _ := raw.([]any)
		for i, value := range clean {
			if i < len(raw) {
				clean[i] = markHiddenValues(raw[i], value)
			}
		}
	case string:
		if text, ok := raw.(string); ok {
			if marked, ok := markHiddenJSON(text, clean); ok {
				return marked
			}
			return markHiddenLines(text, clean)
		}
		return addMark(clean, raw)
	}
	return clean
}

// markHiddenJSON is markHiddenValues for JSON in a string, whose fields are in
// another order when a secret in it was hidden.
func markHiddenJSON(raw, clean string) (string, bool) {
	body := strings.TrimSpace(clean)
	if raw == clean || !strings.HasPrefix(body, "{") && !strings.HasPrefix(body, "[") {
		return "", false
	}
	var before, after any
	for text, value := range map[string]*any{raw: &before, clean: &after} {
		dec := json.NewDecoder(strings.NewReader(text))
		dec.UseNumber()
		if err := dec.Decode(value); err != nil {
			return "", false
		}
	}
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if strings.Contains(body, "\n") {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(markHiddenValues(before, after)); err != nil {
		return "", false
	}
	start, end, _ := strings.Cut(clean, body)
	marked := start + strings.TrimSpace(out.String()) + end
	return marked, hiddenValueMark.ReplaceAllString(marked, "") == clean
}

// markHiddenLines is markHiddenValues for a text. A hidden value with several
// lines can be one line in clean. If the lines can't be matched, the first hidden
// value gets a mark for the whole text.
func markHiddenLines(raw, clean string) string {
	if raw == clean {
		return clean
	}
	lines, shown := strings.Split(raw, "\n"), strings.Split(clean, "\n")
	next := 0 // the line of raw that shown[i] starts with
	for i, line := range shown {
		start := next
		next = len(lines)
		if i+1 < len(shown) {
			prefix, _, hidden := strings.Cut(shown[i+1], redaction.HiddenValue)
			next = start + 1
			for k := next; len(lines)-k >= len(shown)-i-1; k++ {
				if lines[k] == shown[i+1] || hidden && strings.TrimSpace(prefix) != "" && strings.HasPrefix(lines[k], prefix) {
					next = k
					break
				}
			}
		}
		start, next = min(start, len(lines)), min(next, len(lines))
		if was := strings.Join(lines[start:next], "\n"); line != was {
			if len(shown) > 1 && !strings.Contains(line, redaction.HiddenValue) {
				return addMark(clean, raw) // not the same lines
			}
			shown[i] = addMark(line, was)
		}
	}
	return strings.Join(shown, "\n")
}

// manifestSeparator matches the document separators releaseutil.SplitManifests
// splits on.
var manifestSeparator = regexp.MustCompile(`(?:^|\s*\n)---\s*`)

// redactSecretManifests hides the secrets in the documents of a rendered
// manifest, and long runs of base64 characters, which can be a bare hash. It
// leaves every document without any byte-for-byte untouched.
func redactSecretManifests(manifest string) string {
	return hiddenValueMark.ReplaceAllString(markedManifests(manifest), "")
}

// markedManifests is redactSecretManifests with a hiddenValueMark at each
// hidden value.
func markedManifests(manifest string) string {
	seps := manifestSeparator.FindAllStringIndex(manifest, -1)
	var out strings.Builder
	start := 0
	for _, sep := range append(seps, []int{len(manifest), len(manifest)}) {
		out.WriteString(redactSecretDocument(manifest[start:sep[0]]))
		out.WriteString(manifest[sep[0]:sep[1]])
		start = sep[1]
	}
	return out.String()
}

// redactStrings is RedactSecrets for every string in a document.
func redactStrings(node any) any {
	switch node := node.(type) {
	case map[string]any:
		for name, value := range node {
			node[name] = redactStrings(value)
		}
	case []any:
		for i, value := range node {
			node[i] = redactStrings(value)
		}
	case string:
		return redaction.RedactSecrets(node)
	}
	return node
}

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// redactSecretDocument masks Secret values in one manifest document. A document
// that doesn't parse is withheld whole: the diff goes to an AI model, and a
// regex can't tell a malformed Secret from anything else.
func redactSecretDocument(doc string) string {
	if strings.TrimSpace(stripYAMLComments(doc)) == "" {
		return markHiddenLines(doc, redaction.RedactSecrets(doc))
	}
	var obj, raw map[string]any
	if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
		return "# [REDACTED: unparseable manifest document]"
	}
	if !redactSecretObject(obj, "") {
		// Redacted as text, a document keeps its layout. The object tells
		// whether that found everything.
		text := redaction.RedactSecrets(doc)
		var check map[string]any
		if err := yaml.Unmarshal([]byte(text), &check); err == nil {
			before, _ := yaml.Marshal(check)
			redaction.RedactObject(check)
			if after, err := yaml.Marshal(check); err == nil && bytes.Equal(before, after) {
				return markHiddenLines(doc, text)
			}
		}
	}
	redaction.RedactObject(obj)
	if err := yaml.Unmarshal([]byte(doc), &raw); err != nil {
		return "# [REDACTED: unparseable manifest document]"
	}
	b, err := yaml.Marshal(markHiddenValues(raw, redactStrings(obj)))
	if err != nil {
		return "# [REDACTED: unparseable manifest document]"
	}
	// Keep the "# Source:" comment Helm puts above each document.
	var comments strings.Builder
	for _, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			break
		}
		if strings.HasPrefix(strings.TrimSpace(line), "# Source: ") {
			comments.WriteString(line + "\n")
		}
	}
	return comments.String() + strings.TrimSuffix(string(b), "\n")
}

// redactSecretObject masks Secret data and stringData values, drops the
// last-applied annotation (a full copy of the object, Secret values included)
// and descends into List items. It reports whether anything changed.
func redactSecretObject(obj map[string]any, defaultKind string) bool {
	kind, _ := obj["kind"].(string)
	if kind == "" {
		kind = defaultKind
	}
	changed := false
	if meta, ok := obj["metadata"].(map[string]any); ok {
		if ann, ok := meta["annotations"].(map[string]any); ok {
			if _, has := ann[lastAppliedAnnotation]; has {
				delete(ann, lastAppliedAnnotation)
				changed = true
			}
		}
	}
	if kind == "Secret" {
		for _, field := range []string{"data", "stringData"} {
			values, ok := obj[field].(map[string]any)
			if !ok {
				if obj[field] != nil {
					obj[field] = "[REDACTED]"
					changed = true
				}
				continue
			}
			for k := range values {
				values[k] = "[REDACTED]"
				changed = true
			}
		}
	}
	if items, ok := obj["items"].([]any); ok {
		itemKind := ""
		if kind == "SecretList" {
			itemKind = "Secret"
		}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok && redactSecretObject(m, itemKind) {
				changed = true
			}
		}
	}
	return changed
}

func stripYAMLComments(doc string) string {
	var b strings.Builder
	for _, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func releaseNotes(rel *release.Release) string {
	if rel == nil || rel.Info == nil {
		return ""
	}
	return rel.Info.Notes
}

// GetHooksDiff returns a hook metadata diff between two revisions.
func (c *Client) GetHooksDiff(namespace, name string, revision1, revision2 int) (*HooksDiff, error) {
	return c.getHooksDiff(context.Background(), namespace, name, revision1, revision2, nil)
}

// GetHooksDiffAsUser is GetHooksDiff with K8s impersonation.
func (c *Client) GetHooksDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*HooksDiff, error) {
	return c.getHooksDiff(ctx, namespace, name, revision1, revision2, user)
}

func (c *Client) getHooksDiff(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*HooksDiff, error) {
	rel1, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision1, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision1, err)
	}
	rel2, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision2, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision2, err)
	}
	removed, added, modified, unchanged := diffHooks(extractHooks(c.conn, rel1), extractHooks(c.conn, rel2))
	return &HooksDiff{
		Revision1: revision1,
		Revision2: revision2,
		Added:     nonNilHelmHooks(added),
		Removed:   nonNilHelmHooks(removed),
		Modified:  nonNilHelmHooks(modified),
		Unchanged: nonNilHelmHooks(unchanged),
	}, nil
}

func nonNilHelmHooks(hooks []HelmHook) []HelmHook {
	if hooks == nil {
		return []HelmHook{}
	}
	return hooks
}

// GetResourceDiff returns added/removed rendered resources between two revisions.
func (c *Client) GetResourceDiff(namespace, name string, revision1, revision2 int) (*ResourceDiff, error) {
	return c.getResourceDiff(context.Background(), namespace, name, revision1, revision2, nil)
}

// GetResourceDiffAsUser is GetResourceDiff with K8s impersonation.
func (c *Client) GetResourceDiffAsUser(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*ResourceDiff, error) {
	return c.getResourceDiff(ctx, namespace, name, revision1, revision2, user)
}

func (c *Client) getResourceDiff(ctx context.Context, namespace, name string, revision1, revision2 int, user *pkgauth.User) (*ResourceDiff, error) {
	rel1, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision1, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision1, err)
	}
	rel2, err := c.getReleaseRevisionAsUser(ctx, namespace, name, revision2, user)
	if err != nil {
		return nil, fmt.Errorf("failed to get release revision %d: %w", revision2, err)
	}
	leftResources, leftParseErrors := parseManifestResourceObjects(c.conn, rel1.Manifest, rel1.Namespace)
	rightResources, rightParseErrors := parseManifestResourceObjects(c.conn, rel2.Manifest, rel2.Namespace)
	removed, added, common := diffResourceRefs(resourceRefsFromRendered(leftResources), resourceRefsFromRendered(rightResources))
	modified, unchanged := diffRenderedResourceObjects(common, leftResources, rightResources)
	return &ResourceDiff{
		Revision1:       revision1,
		Revision2:       revision2,
		Added:           nonNilResourceRefs(added),
		Removed:         nonNilResourceRefs(removed),
		Modified:        nonNilResourceChanges(modified),
		Unchanged:       nonNilResourceRefs(unchanged),
		ParseErrorCount: leftParseErrors + rightParseErrors,
	}, nil
}

func nonNilResourceRefs(refs []ResourceRef) []ResourceRef {
	if refs == nil {
		return []ResourceRef{}
	}
	return refs
}

func nonNilResourceChanges(changes []ResourceChange) []ResourceChange {
	if changes == nil {
		return []ResourceChange{}
	}
	return changes
}

func (c *Client) getReleaseRevisionAsUser(ctx context.Context, namespace, name string, revision int, user *pkgauth.User) (*release.Release, error) {
	var (
		actionConfig *action.Configuration
		err          error
	)
	if user == nil {
		actionConfig, err = c.getActionConfig(namespace)
	} else {
		actionConfig, err = c.actionConfigForRequest(ctx, namespace, user)
	}
	if err != nil {
		return nil, err
	}
	getAction := action.NewGet(actionConfig)
	if revision > 0 {
		getAction.Version = revision
	}
	rel, err := getAction.Run(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get helm release: %w", err)
	}
	return rel, nil
}

func computeRedactedValuesDiff(values1, values2 *HelmValues, rev1, rev2 int, allValues bool) (string, error) {
	marked := func(values map[string]any) map[string]any {
		clean := cloneInstallValues(values)
		redaction.RedactHelmValues(clean)
		markHiddenValues(values, clean)
		return clean
	}
	var clean1, clean2 HelmValues
	if allValues {
		clean1.Computed, clean2.Computed = marked(values1.Computed), marked(values2.Computed)
	} else {
		clean1.UserSupplied, clean2.UserSupplied = marked(values1.UserSupplied), marked(values2.UserSupplied)
	}
	diff, err := computeValuesDiff(&clean1, &clean2, rev1, rev2, allValues)
	return hiddenValueMark.ReplaceAllString(diff, ""), err
}

func computeValuesDiff(values1, values2 *HelmValues, rev1, rev2 int, allValues bool) (string, error) {
	var left, right map[string]any
	if allValues {
		left = values1.Computed
		right = values2.Computed
	} else {
		left = values1.UserSupplied
		right = values2.UserSupplied
	}
	leftYAML, err := valuesMapYAML(left)
	if err != nil {
		return "", fmt.Errorf("failed to serialize values for revision %d: %w", rev1, err)
	}
	rightYAML, err := valuesMapYAML(right)
	if err != nil {
		return "", fmt.Errorf("failed to serialize values for revision %d: %w", rev2, err)
	}
	return computeDiff(leftYAML, rightYAML, rev1, rev2), nil
}

func valuesMapYAML(values map[string]any) (string, error) {
	if len(values) == 0 {
		return "", nil
	}
	b, err := yaml.Marshal(values)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

func resourceRefs(resources []OwnedResource) []ResourceRef {
	refs := make([]ResourceRef, 0, len(resources))
	for _, r := range resources {
		refs = append(refs, ResourceRef{
			Kind:       r.Kind,
			APIVersion: r.APIVersion,
			Name:       r.Name,
			Namespace:  r.Namespace,
		})
	}
	sortResourceRefs(refs)
	return refs
}

func resourceRefsFromRendered(resources []renderedResource) []ResourceRef {
	refs := make([]ResourceRef, 0, len(resources))
	for _, r := range resources {
		refs = append(refs, r.Ref)
	}
	sortResourceRefs(refs)
	return refs
}

func diffResourceRefs(left, right []ResourceRef) (removed, added, unchanged []ResourceRef) {
	leftMap := make(map[string]ResourceRef, len(left))
	rightMap := make(map[string]ResourceRef, len(right))
	for _, ref := range left {
		leftMap[resourceRefKey(ref)] = ref
	}
	for _, ref := range right {
		rightMap[resourceRefKey(ref)] = ref
	}
	for key, ref := range leftMap {
		if _, ok := rightMap[key]; ok {
			unchanged = append(unchanged, ref)
			continue
		}
		removed = append(removed, ref)
	}
	for key, ref := range rightMap {
		if _, ok := leftMap[key]; ok {
			continue
		}
		added = append(added, ref)
	}
	sortResourceRefs(removed)
	sortResourceRefs(added)
	sortResourceRefs(unchanged)
	return removed, added, unchanged
}

func diffHooks(left, right []HelmHook) (removed, added, modified, unchanged []HelmHook) {
	leftMap := make(map[string]HelmHook, len(left))
	rightMap := make(map[string]HelmHook, len(right))
	for _, hook := range left {
		leftMap[helmHookKey(hook)] = hook
	}
	for _, hook := range right {
		rightMap[helmHookKey(hook)] = hook
	}
	for key, hook := range leftMap {
		next, ok := rightMap[key]
		if !ok {
			removed = append(removed, hook)
			continue
		}
		if helmHookSignature(hook) == helmHookSignature(next) {
			unchanged = append(unchanged, next)
			continue
		}
		next.ManifestChanged = hook.ManifestDigest != next.ManifestDigest
		modified = append(modified, next)
	}
	for key, hook := range rightMap {
		if _, ok := leftMap[key]; ok {
			continue
		}
		added = append(added, hook)
	}
	sortHelmHooks(removed)
	sortHelmHooks(added)
	sortHelmHooks(modified)
	sortHelmHooks(unchanged)
	return removed, added, modified, unchanged
}

func sortHelmHooks(hooks []HelmHook) {
	sort.Slice(hooks, func(i, j int) bool {
		return helmHookKey(hooks[i]) < helmHookKey(hooks[j])
	})
}

func helmHookKey(hook HelmHook) string {
	return hook.Namespace + "/" + hook.Kind + "/" + hook.Name
}

func helmHookSignature(hook HelmHook) string {
	stable := struct {
		Path              string
		ManifestDigest    string
		Events            []string
		Weight            int
		DeletePolicies    []string
		OutputLogPolicies []string
	}{
		Path:              hook.Path,
		ManifestDigest:    hook.ManifestDigest,
		Events:            sortedStrings(hook.Events),
		Weight:            hook.Weight,
		DeletePolicies:    sortedStrings(hook.DeletePolicies),
		OutputLogPolicies: sortedStrings(hook.OutputLogPolicies),
	}
	b, err := json.Marshal(stable)
	if err != nil {
		return fmt.Sprintf("%#v", stable)
	}
	return string(b)
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func sortResourceRefs(refs []ResourceRef) {
	sort.Slice(refs, func(i, j int) bool {
		return resourceRefKey(refs[i]) < resourceRefKey(refs[j])
	})
}

func resourceRefKey(ref ResourceRef) string {
	return ref.APIVersion + "/" + ref.Kind + "/" + ref.Namespace + "/" + ref.Name
}

func diffRenderedResourceObjects(common []ResourceRef, leftResources, rightResources []renderedResource) (modified []ResourceChange, unchanged []ResourceRef) {
	leftMap := renderedResourceMap(leftResources)
	rightMap := renderedResourceMap(rightResources)
	for _, ref := range common {
		oldResource, oldOK := leftMap[resourceRefKey(ref)]
		newResource, newOK := rightMap[resourceRefKey(ref)]
		if !oldOK || !newOK {
			unchanged = append(unchanged, ref)
			continue
		}
		diff := k8s.ComputeDiffFromUnstructured(
			ref.Kind,
			normalizeRenderedResourceForDiff(oldResource.Object),
			normalizeRenderedResourceForDiff(newResource.Object),
		)
		if diff == nil || len(diff.Fields) == 0 {
			unchanged = append(unchanged, ref)
			continue
		}
		modified = append(modified, ResourceChange{
			ResourceRef: ref,
			Summary:     diff.Summary,
			FieldCount:  len(diff.Fields),
			Fields:      diff.Fields,
		})
	}
	sortResourceChanges(modified)
	sortResourceRefs(unchanged)
	return modified, unchanged
}

func normalizeRenderedResourceForDiff(in *unstructured.Unstructured) *unstructured.Unstructured {
	if in == nil {
		return nil
	}
	out := in.DeepCopy()
	labels := out.GetLabels()
	if len(labels) == 0 {
		return out
	}
	normalized := make(map[string]string, len(labels))
	for key, value := range labels {
		if key == "helm.sh/chart" {
			continue
		}
		normalized[key] = value
	}
	if len(normalized) == 0 {
		unstructured.RemoveNestedField(out.Object, "metadata", "labels")
		return out
	}
	out.SetLabels(normalized)
	return out
}

func renderedResourceMap(resources []renderedResource) map[string]renderedResource {
	out := make(map[string]renderedResource, len(resources))
	for _, resource := range resources {
		out[resourceRefKey(resource.Ref)] = resource
	}
	return out
}

func sortResourceChanges(changes []ResourceChange) {
	sort.Slice(changes, func(i, j int) bool {
		return resourceRefKey(changes[i].ResourceRef) < resourceRefKey(changes[j].ResourceRef)
	})
}

// releaseStorageKey identifies a release independent of where Helm stored the
// record. Flux commonly stores the release secret in its controller namespace
// while the release targets a different namespace.
func releaseStorageKey(rel *release.Release) string {
	if rel == nil {
		return ""
	}
	return fmt.Sprintf("%s/%s/%d", rel.Namespace, rel.Name, rel.Version)
}

func releaseHistoryKey(rel *release.Release) string {
	if rel == nil {
		return ""
	}
	return rel.Namespace + "/" + rel.Name
}

func releaseUpgradeKey(rel *release.Release, storageNamespace string) string {
	if storageNamespace == "" {
		storageNamespace = rel.Namespace
	}
	return storageNamespace + "/" + rel.Name
}

func toHelmReleaseSummary(rel *release.Release, storageNamespace string) HelmRelease {
	hr := HelmRelease{
		Name:             rel.Name,
		Namespace:        rel.Namespace,
		StorageNamespace: storageNamespace,
		Chart:            rel.Chart.Metadata.Name,
		ChartVersion:     rel.Chart.Metadata.Version,
		AppVersion:       rel.Chart.Metadata.AppVersion,
		Status:           rel.Info.Status.String(),
		Revision:         rel.Version,
		Updated:          rel.Info.LastDeployed.Time,
	}
	if hr.StorageNamespace == hr.Namespace {
		hr.StorageNamespace = ""
	}
	return hr
}

// fluxHelmReleaseMap returns a map keyed by "<storageNamespace>/<releaseName>"
// to "<hrNamespace>/<hrName>" for every Flux HelmRelease CR in the cluster.
// Helm releases that match a key were installed by Flux's helm-controller and
// shouldn't be helm-upgraded directly — the next Flux reconcile would revert
// the change. Built from the dynamic informer cache so this is a constant-time
// lookup per release.
//
// Effective storageNamespace: defaults to spec.storageNamespace if set, else
// the HelmRelease's own metadata.namespace. Effective releaseName: defaults
// to the HelmRelease's metadata.name. Both match helm-controller's behavior.
//
// Returns an empty map (not an error) when the cluster has no Flux CRDs or
// the cache lookup fails — the badge is best-effort, not load-bearing.
func fluxHelmReleaseMap(ctx context.Context, conn *k8s.Connection) map[string]string {
	disc, cache := conn.Discovery(), conn.DynamicResourceCache()
	if disc == nil || cache == nil {
		return nil
	}
	gvr, ok := disc.GetGVRWithGroup(fluxHelmReleaseKind, fluxHelmReleaseGroup)
	if !ok {
		return nil
	}
	hrs, err := cache.ListContext(ctx, gvr, "")
	if err != nil || len(hrs) == 0 {
		return nil
	}
	return fluxHelmReleaseKeys(hrs)
}

func fluxHelmReleaseKeys(hrs []*unstructured.Unstructured) map[string]string {
	out := make(map[string]string, len(hrs))
	for _, hr := range hrs {
		// A release installed through spec.kubeConfig lives in another
		// cluster's Helm storage; a same-named local release is not Flux's.
		if !gitops.FluxTargetsLocalCluster(hr) {
			continue
		}
		spec, _, _ := unstructured.NestedMap(hr.Object, "spec")
		releaseName, _ := spec["releaseName"].(string)
		if releaseName == "" {
			releaseName = hr.GetName()
		}
		// helm-controller defaults storageNamespace to the HelmRelease's
		// own namespace, NOT spec.targetNamespace (the latter is where the
		// chart's resources go; the former is where Helm's release Secret
		// lives). The fixture's HelmRelease in flux-system targeting
		// demo-flux-helm stores its release Secret in flux-system, confirming
		// this default.
		storageNs, _ := spec["storageNamespace"].(string)
		if storageNs == "" {
			storageNs = hr.GetNamespace()
		}
		out[storageNs+"/"+releaseName] = hr.GetNamespace() + "/" + hr.GetName()
	}
	return out
}

// scopedFluxOwnership preserves the ownership fact without returning a
// controller reference from a namespace the caller cannot read. Nil access
// is used by internal history/write checks: ownership still blocks direct
// MCP Helm changes, while no controller identity is returned.
func scopedFluxOwnership(discovery *k8s.ResourceDiscovery, name, storageNamespace string, fluxMap map[string]string, access StatusAccess) (bool, string) {
	reference := applyFluxOwnership(name, storageNamespace, fluxMap)
	if reference == "" {
		return false, ""
	}
	namespace, _, valid := strings.Cut(reference, "/")
	if noStatusAccess(access) || !valid {
		return true, ""
	}
	if allowed, _ := access.statusDecision(discovery, "HelmRelease", "helm.toolkit.fluxcd.io", namespace); !allowed {
		return true, ""
	}
	return true, reference
}

// scopedReleaseController applies scopedFluxOwnership's rule to the
// controller: no controller identity from a namespace the caller cannot read,
// while managedByK3s keeps the k3s ownership fact. Flux ownership with its
// identity withheld still wins over a k3s HelmChart.
func scopedReleaseController(discovery *k8s.ResourceDiscovery, managedByFlux bool, fluxReference string, k3s k3sOwner, access StatusAccess) (controller *ReleaseController, managedByK3s bool) {
	if managedByFlux {
		if fluxReference == "" {
			return nil, false
		}
		return releaseController(fluxReference, k3s), false
	}
	if k3s.chart == "" {
		return nil, false
	}
	namespace, _, _ := strings.Cut(k3s.chart, "/")
	if noStatusAccess(access) {
		return nil, true
	}
	if allowed, _ := access.statusDecision(discovery, k3sHelmChartKind, k3sHelmGroup, namespace); !allowed {
		return nil, true
	}
	return releaseController("", k3s), true
}

// applyFluxOwnership stamps ManagedByFluxHelmRelease on a HelmRelease (or
// HelmReleaseDetail via the type-conversion call sites). storageNamespace is
// the release's actual storage namespace (callers normalize when it equals
// the release namespace — pass the un-normalized value here so the lookup
// matches helm-controller's map).
func applyFluxOwnership(name, storageNamespace string, fluxMap map[string]string) string {
	if fluxMap == nil {
		return ""
	}
	return fluxMap[storageNamespace+"/"+name]
}

const (
	k3sHelmGroup           = "helm.cattle.io"
	k3sHelmChartKind       = "HelmChart"
	k3sHelmChartConfigKind = "HelmChartConfig"
)

// k3sOwner is the k3s/RKE2 HelmChart that installs a release and, when one
// exists, the HelmChartConfig that overrides its values ("namespace/name").
// configKnown: the configs were read completely, so an empty config means
// none exists rather than none was seen.
// addon: the k3s Addon (server manifest) that applies the HelmChart, if any.
type k3sOwner struct {
	chart, config, addon string
	configKnown          bool
}

// k3sTarget is the release a HelmChart installs: its own name, in
// spec.targetNamespace or else the HelmChart's namespace. helm-controller
// runs helm with that namespace, so the release Secret is stored there.
func k3sTarget(u *unstructured.Unstructured) releaseKey {
	ns, _, _ := unstructured.NestedString(u.Object, "spec", "targetNamespace")
	if ns == "" {
		ns = u.GetNamespace()
	}
	return releaseKey{namespace: ns, name: u.GetName()}
}

// k3sHelmControllerManages mirrors helm-controller's shouldManage: it skips a
// HelmChart with no chart, one marked unmanaged, and one another controller
// claimed. "helm-controller" is the name k3s, RKE2 and the standalone
// controller register by default; a chart not yet claimed will be.
func k3sHelmControllerManages(u *unstructured.Unstructured) bool {
	chart, _, _ := unstructured.NestedString(u.Object, "spec", "chart")
	content, _, _ := unstructured.NestedString(u.Object, "spec", "chartContent")
	if chart == "" && content == "" {
		return false
	}
	annotations := u.GetAnnotations()
	if _, ok := annotations["helmcharts.helm.cattle.io/unmanaged"]; ok {
		return false
	}
	if by, ok := annotations["helmcharts.cattle.io/managed-by"]; ok && by != "helm-controller" {
		return false
	}
	return true
}

// k3sAddon is the name of the k3s Addon whose manifest applies u: k3s's deploy
// controller applies server manifests through wrangler with the Addon as owner,
// and re-applies them, so such a HelmChart comes back after a delete.
func k3sAddon(u *unstructured.Unstructured) string {
	annotations := u.GetAnnotations()
	if annotations["objectset.rio.cattle.io/owner-gvk"] != "k3s.cattle.io/v1, Kind=Addon" {
		return ""
	}
	return annotations["objectset.rio.cattle.io/owner-name"]
}

// k3sHelmChartKeys maps "targetNamespace/name" to the HelmChart (and its
// same-named HelmChartConfig) that installs that release. configsKnown says
// whether configs holds every HelmChartConfig in a namespace, so a missing one
// can be reported as absent rather than unknown.
func k3sHelmChartKeys(configsKnown func(namespace string) bool, charts, configs []*unstructured.Unstructured) map[string]k3sOwner {
	if len(charts) == 0 {
		return nil
	}
	configured := map[string]bool{}
	for _, c := range configs {
		configured[c.GetNamespace()+"/"+c.GetName()] = true
	}
	out := make(map[string]k3sOwner, len(charts))
	ambiguous := map[string]bool{}
	for _, c := range charts {
		if !k3sHelmControllerManages(c) {
			continue
		}
		target := k3sTarget(c)
		key := target.namespace + "/" + target.name
		owner := k3sOwner{chart: c.GetNamespace() + "/" + c.GetName(), addon: k3sAddon(c), configKnown: configsKnown(c.GetNamespace())}
		if configured[owner.chart] {
			owner.config = owner.chart
		}
		// Two HelmCharts installing one release can't be told apart: credit
		// neither (unlike Flux, where the last HelmRelease seen is kept).
		if prev, ok := out[key]; ok && prev.chart != owner.chart {
			ambiguous[key] = true
		}
		out[key] = owner
	}
	for key := range ambiguous {
		delete(out, key)
	}
	return out
}

// k3sHelmChartMap is fluxHelmReleaseMap for k3s: best effort, read from
// Radar's cache, nil when the cluster has no helm.cattle.io kinds or the read
// fails. The observed path reads only what the caller can see (stampScan).
// The objects are read without copying (HelmCharts can carry a whole chart in
// spec.chartContent); k3sHelmChartKeys only reads them and keeps strings.
func k3sHelmChartMap(ctx context.Context, conn *k8s.Connection) map[string]k3sOwner {
	discovery, dc := conn.Discovery(), conn.DynamicResourceCache()
	if discovery == nil || dc == nil {
		return nil
	}
	list := func(kind string) ([]*unstructured.Unstructured, schema.GroupVersionResource, error) {
		gvr, ok := discovery.GetGVRWithGroup(kind, k3sHelmGroup)
		if !ok {
			return nil, gvr, k8s.ErrUnknownDynamicKind
		}
		items, err := dc.ListReadOnlyContext(ctx, gvr, "")
		return items, gvr, err
	}
	charts, _, err := list(k3sHelmChartKind)
	if err != nil || len(charts) == 0 {
		return nil
	}
	// The read doesn't wait for the watch to sync: absence is claimed only
	// where the HelmChartConfig informer had synced for that namespace before
	// the read, so a sync landing between the two can't bless an empty read.
	synced := map[string]bool{}
	if configGVR, ok := discovery.GetGVRWithGroup(k3sHelmChartConfigKind, k3sHelmGroup); ok {
		for _, c := range charts {
			if ns := c.GetNamespace(); !synced[ns] {
				synced[ns] = dc.IsNamespaceSynced(configGVR, ns)
			}
		}
	}
	configs, _, err := list(k3sHelmChartConfigKind)
	known := func(namespace string) bool { return err == nil && synced[namespace] }
	return k3sHelmChartKeys(known, charts, configs)
}

// k3sConfigsUnknown is for reads that may not see every HelmChartConfig.
func k3sConfigsUnknown(string) bool { return false }

type helmReleaseStorageSnapshot struct {
	deployed          map[string]*release.Release
	storageNamespaces map[string]string
	histories         map[string][]HelmRevision
	latest            []*release.Release
}

// storageClient reads Helm release Secrets on the same cluster as c's action
// configurations: the explicit rest.Config when c has one, else Radar's
// captured connection. With Secret collection turned off it refuses Radar's
// own identities.
func (c *Client) storageClient(user *pkgauth.User) (kubernetes.Interface, error) {
	if k8s.OwnSecretReadBlocked(user) {
		return nil, k8s.ErrSecretCollectionDisabled
	}
	if c.restConfig == nil && user == nil {
		if client := c.conn.ClientInterface(); client != nil {
			return client, nil
		}
		return nil, fmt.Errorf("kubernetes client not initialized for release storage lookup")
	}
	cfg := c.config()
	if cfg == nil {
		return nil, fmt.Errorf("kubernetes config not initialized for release storage lookup")
	}
	if user != nil {
		cfg = k8s.UserRESTConfig(cfg, user)
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build client for release storage lookup: %w", err)
	}
	return client, nil
}

// helmReleaseStorageSnapshotWithClient reads every Helm release Secret in
// namespace ("" for all). The list carries each revision's full encoded
// release, so on clusters with many or large releases it is the slowest read
// Radar makes; ctx bounds both the read and the decoding.
func helmReleaseStorageSnapshotWithClient(ctx context.Context, client kubernetes.Interface, namespace string) (*helmReleaseStorageSnapshot, error) {
	secrets, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "owner=helm",
	})
	if err != nil {
		return nil, fmt.Errorf("failed to inspect release storage namespaces: %w", err)
	}
	return helmReleaseStorageSnapshotFromSecrets(ctx, secrets.Items)
}

// helmReleaseStorageSnapshotFromSecrets decodes release Secrets and groups
// their revisions by release.
func helmReleaseStorageSnapshotFromSecrets(ctx context.Context, secrets []corev1.Secret) (*helmReleaseStorageSnapshot, error) {
	snapshot := &helmReleaseStorageSnapshot{
		storageNamespaces: make(map[string]string, len(secrets)),
		histories:         make(map[string][]HelmRevision),
	}
	latestByRelease := make(map[string]*release.Release)
	for _, secret := range secrets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		encoded := secret.Data["release"]
		if len(encoded) == 0 {
			continue
		}
		rel, err := decodeHelmReleaseData(string(encoded))
		if err != nil {
			log.Printf("[helm] failed to decode release secret %s/%s: %v", secret.Namespace, secret.Name, err)
			continue
		}
		// Helm stores Release.Labels on the Secret, not in the encoded payload.
		// Restore them like Helm's own List does, so the batch upgrade check sees
		// the recorded chart source.
		rel.Labels = secret.Labels
		snapshot.storageNamespaces[releaseStorageKey(rel)] = secret.Namespace

		historyKey := releaseHistoryKey(rel)
		if rel.Info != nil && rel.Info.Status == release.StatusDeployed {
			if snapshot.deployed == nil {
				snapshot.deployed = make(map[string]*release.Release)
			}
			if previous := snapshot.deployed[historyKey]; previous == nil || rel.Version > previous.Version {
				snapshot.deployed[historyKey] = rel
			}
		}
		if revision, ok := toHelmRevision(rel); ok {
			snapshot.histories[historyKey] = append(snapshot.histories[historyKey], revision)
		}

		if latest, exists := latestByRelease[historyKey]; !exists || latest.Version <= rel.Version {
			latestByRelease[historyKey] = rel
		}
	}
	for key := range snapshot.histories {
		sort.Slice(snapshot.histories[key], func(i, j int) bool {
			return snapshot.histories[key][i].Revision > snapshot.histories[key][j].Revision
		})
		if len(snapshot.histories[key]) > releaseHistoryMax {
			snapshot.histories[key] = snapshot.histories[key][:releaseHistoryMax]
		}
	}
	snapshot.latest = make([]*release.Release, 0, len(latestByRelease))
	for _, rel := range latestByRelease {
		if !helmListAllIncludes(rel) {
			continue
		}
		snapshot.latest = append(snapshot.latest, rel)
	}
	return snapshot, nil
}

func helmListAllIncludes(rel *release.Release) bool {
	if rel == nil || rel.Info == nil || rel.Chart == nil || rel.Chart.Metadata == nil {
		return false
	}
	return action.ListAll&action.ListAll.FromName(rel.Info.Status.String()) != 0
}

func decodeHelmReleaseData(data string) (*release.Release, error) {
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, err
	}
	if len(b) > 3 && bytes.Equal(b[0:3], []byte{0x1f, 0x8b, 0x08}) {
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		b, err = io.ReadAll(r)
		if err != nil {
			return nil, err
		}
	}
	var rel release.Release
	if err := json.Unmarshal(b, &rel); err != nil {
		return nil, err
	}
	return &rel, nil
}

// computeResourceHealth analyzes owned resources and returns overall health
// status. It counts built-in workloads and Pods only, and none whose status was
// withheld from the caller; when one was, an unread part could be the broken
// one, so it doesn't claim "healthy".
func computeResourceHealth(resources []OwnedResource) (health, issue, summary string) {
	if len(resources) == 0 {
		return "unknown", "", ""
	}

	var unhealthyCount, degradedCount, healthyCount, unknownCount int
	withheld := false
	var primaryIssue string
	var issueSeverity int // 0=none, 1=degraded, 2=unhealthy

	// Track workload stats for summary
	var totalPods, readyPods int
	var workloadIssues []string

	for _, r := range resources {
		if _, ok := builtInGroup(r); !ok {
			continue
		}
		if r.StatusUnread != "" {
			switch r.Kind {
			case "Deployment", "DaemonSet", "StatefulSet", "ReplicaSet", "Pod":
				withheld = true
			}
			continue
		}
		// Skip non-workload resources for health calculation
		switch r.Kind {
		case "Deployment", "DaemonSet", "StatefulSet", "ReplicaSet":
			// Parse ready string like "2/3"
			if r.Ready != "" {
				var ready, total int
				if _, err := fmt.Sscanf(r.Ready, "%d/%d", &ready, &total); err == nil {
					totalPods += total
					readyPods += ready
				}
			}

			// Check for issues
			if r.Issue != "" {
				if primaryIssue == "" || issueSeverity < 2 {
					primaryIssue = r.Issue
					issueSeverity = 2
				}
				workloadIssues = append(workloadIssues, fmt.Sprintf("%s: %s", r.Name, r.Issue))
				unhealthyCount++
			} else if r.Status == "Running" || r.Status == "Active" {
				healthyCount++
			} else if r.Status == "Progressing" {
				degradedCount++
			} else if r.Status != "" {
				unknownCount++
			}

		case "Pod":
			totalPods++
			if r.Issue != "" {
				if primaryIssue == "" || issueSeverity < 2 {
					primaryIssue = r.Issue
					issueSeverity = 2
				}
				unhealthyCount++
			} else if r.Status == "Running" {
				readyPods++
				healthyCount++
			} else if r.Status == "Pending" || r.Status == "ContainerCreating" {
				degradedCount++
			} else if r.Status == "Failed" || r.Status == "Error" {
				unhealthyCount++
			}
		}
	}

	// Determine overall health
	if unhealthyCount > 0 {
		health = "unhealthy"
	} else if degradedCount > 0 {
		health = "degraded"
	} else if healthyCount > 0 && !withheld {
		health = "healthy"
	} else {
		health = "unknown"
	}

	issue = primaryIssue

	// Build summary
	if totalPods > 0 {
		if primaryIssue != "" {
			summary = fmt.Sprintf("%d/%d %s", readyPods, totalPods, primaryIssue)
		} else if readyPods < totalPods {
			summary = fmt.Sprintf("%d/%d ready", readyPods, totalPods)
		} else {
			summary = fmt.Sprintf("%d/%d ready", readyPods, totalPods)
		}
	}

	return health, issue, summary
}

// toHelmRevision converts a helm release to a revision entry.
func toHelmRevision(rel *release.Release) (HelmRevision, bool) {
	if rel == nil || rel.Info == nil || rel.Chart == nil || rel.Chart.Metadata == nil {
		return HelmRevision{}, false
	}
	return HelmRevision{
		Revision:    rel.Version,
		Status:      rel.Info.Status.String(),
		Chart:       rel.Chart.Metadata.Name + "-" + rel.Chart.Metadata.Version,
		AppVersion:  rel.Chart.Metadata.AppVersion,
		Description: rel.Info.Description,
		Updated:     rel.Info.LastDeployed.Time,
		Deleted:     rel.Info.Deleted.Time,
	}, true
}

func toHelmHistoryRevisions(revisions []HelmRevision) []helmhistory.Revision {
	out := make([]helmhistory.Revision, 0, len(revisions))
	for _, r := range revisions {
		out = append(out, helmhistory.Revision{
			Revision:    r.Revision,
			Status:      r.Status,
			Chart:       r.Chart,
			AppVersion:  r.AppVersion,
			Description: r.Description,
			Updated:     r.Updated,
			Deleted:     r.Deleted,
		})
	}
	return out
}

type renderedResource struct {
	Ref    ResourceRef
	Object *unstructured.Unstructured
}

func parseManifestResourceObjects(conn *k8s.Connection, manifest, defaultNamespace string) ([]renderedResource, int) {
	resources := []renderedResource{}
	parseErrorCount := 0
	var appendObject func(*unstructured.Unstructured)
	appendObject = func(obj *unstructured.Unstructured) {
		// Kubernetes' decoder treats any present items key as a list, so an empty
		// rendered loop (items: null) is an empty List, not an unidentified object.
		if items, ok := obj.Object["items"]; ok && items == nil {
			return
		}
		// Helm's resource builder flattens List and typed-list documents recursively.
		// Do not silently report their children as absent from a preview.
		if obj.IsList() {
			items := obj.Object["items"].([]any)
			for _, item := range items {
				child, ok := item.(map[string]any)
				if !ok {
					parseErrorCount++
					continue
				}
				itemObject := &unstructured.Unstructured{Object: child}
				// Match Kubernetes' typed-list decoder; partially specified types
				// stay invalid instead of having an inferred field filled in.
				if itemObject.GetKind() == "" && itemObject.GetAPIVersion() == "" {
					itemObject.SetKind(strings.TrimSuffix(obj.GetKind(), "List"))
					itemObject.SetAPIVersion(obj.GetAPIVersion())
				}
				appendObject(itemObject)
			}
			return
		}
		if obj.GetKind() == "" || obj.GetName() == "" || obj.GetAPIVersion() == "" {
			parseErrorCount++
			return
		}
		apiGroup := ""
		if group, _, ok := strings.Cut(obj.GetAPIVersion(), "/"); ok {
			apiGroup = group
		}
		clusterScoped, _, _ := conn.Discovery().ClassifyKindScope(obj.GetKind(), apiGroup)
		if obj.GetNamespace() == "" && !clusterScoped {
			obj.SetNamespace(defaultNamespace)
		}
		resources = append(resources, renderedResource{
			Ref: ResourceRef{
				Kind:       obj.GetKind(),
				APIVersion: obj.GetAPIVersion(),
				Name:       obj.GetName(),
				Namespace:  obj.GetNamespace(),
			},
			Object: obj,
		})
	}
	for _, m := range releaseutil.SplitManifests(manifest) {
		if strings.TrimSpace(m) == "" {
			continue
		}
		encoded, err := yaml.YAMLToJSON([]byte(m))
		if err != nil {
			parseErrorCount++
			continue
		}
		// Helm's resource builder skips null documents, including templates
		// that render only comments when their resource condition is false.
		if string(encoded) == "null" {
			continue
		}
		var obj unstructured.Unstructured
		if err := json.Unmarshal(encoded, &obj.Object); err != nil {
			parseErrorCount++
			continue
		}
		appendObject(&obj)
	}
	sort.Slice(resources, func(i, j int) bool { return resourceRefKey(resources[i].Ref) < resourceRefKey(resources[j].Ref) })
	return resources, parseErrorCount
}

// parseManifestResources extracts K8s resources from a rendered manifest
func parseManifestResources(conn *k8s.Connection, manifest, defaultNamespace string) []OwnedResource {
	rendered, _ := parseManifestResourceObjects(conn, manifest, defaultNamespace)
	resources := make([]OwnedResource, 0, len(rendered))
	for _, resource := range rendered {
		resources = append(resources, OwnedResource{
			Kind:       resource.Ref.Kind,
			APIVersion: resource.Ref.APIVersion,
			Name:       resource.Ref.Name,
			Namespace:  resource.Ref.Namespace,
		})
	}

	// Sort by kind, then name
	sort.Slice(resources, func(i, j int) bool {
		if resources[i].Kind != resources[j].Kind {
			return resources[i].Kind < resources[j].Kind
		}
		return resources[i].Name < resources[j].Name
	})

	return resources
}

// enrichResourcesWithStatus adds live status from the k8s cache to the
// built-in objects access lets the caller see, and marks the ones it withholds.
func enrichResourcesWithStatus(conn *k8s.Connection, resources []OwnedResource, access StatusAccess) {
	cache := conn.ResourceCache()
	if cache == nil {
		return
	}

	for i := range resources {
		group, ok := builtInGroup(resources[i])
		if !ok {
			continue
		}
		lookup, reason := access.statusDecision(conn.Discovery(), resources[i].Kind, group, resources[i].Namespace)
		if !lookup {
			resources[i].StatusUnread = reason
			continue
		}
		status := cache.GetResourceStatus(resources[i].Kind, resources[i].Namespace, resources[i].Name)
		if status != nil {
			resources[i].Status = status.Status
			resources[i].Ready = status.Ready
			resources[i].Message = status.Message
			resources[i].Summary = status.Summary
			resources[i].Issue = status.Issue
		}
	}
}

// computeDiff generates a unified diff between two manifests using LCS algorithm
func computeDiff(manifest1, manifest2 string, rev1, rev2 int) string {
	var result bytes.Buffer
	result.WriteString(fmt.Sprintf("--- Revision %d\n", rev1))
	result.WriteString(fmt.Sprintf("+++ Revision %d\n", rev2))

	lines1 := strings.Split(manifest1, "\n")
	lines2 := strings.Split(manifest2, "\n")

	result.WriteString(computeUnifiedDiff(lines1, lines2))

	return result.String()
}

// computeUnifiedDiff creates a unified diff from two sets of lines
func computeUnifiedDiff(lines1, lines2 []string) string {
	var result bytes.Buffer

	// Use LCS-based diff algorithm
	lcs := computeLCS(lines1, lines2)

	i, j := 0, 0
	lcsIdx := 0

	// Track hunks for unified diff format
	var hunkLines []string
	hunkStart1, hunkStart2 := 1, 1
	hunkLen1, hunkLen2 := 0, 0
	contextLines := 3
	pendingContext := []string{}

	flushHunk := func() {
		if len(hunkLines) > 0 {
			result.WriteString(fmt.Sprintf("@@ -%d,%d +%d,%d @@\n",
				hunkStart1, hunkLen1, hunkStart2, hunkLen2))
			for _, line := range hunkLines {
				result.WriteString(line)
				result.WriteString("\n")
			}
			hunkLines = nil
			hunkLen1, hunkLen2 = 0, 0
		}
	}

	for i < len(lines1) || j < len(lines2) {
		if lcsIdx < len(lcs) && i < len(lines1) && j < len(lines2) &&
			lines1[i] == lcs[lcsIdx] && lines2[j] == lcs[lcsIdx] {
			// Common line
			if len(hunkLines) > 0 {
				// Add context to current hunk
				hunkLines = append(hunkLines, " "+lines1[i])
				hunkLen1++
				hunkLen2++
				pendingContext = append(pendingContext, " "+lines1[i])
				if len(pendingContext) > contextLines {
					// Too much context, might need to end hunk
					flushHunk()
					pendingContext = nil
					hunkStart1 = i + 2
					hunkStart2 = j + 2
				}
			}
			i++
			j++
			lcsIdx++
		} else if i < len(lines1) && (lcsIdx >= len(lcs) || lines1[i] != lcs[lcsIdx]) {
			// Line removed
			if len(hunkLines) == 0 {
				// Start new hunk with context
				hunkStart1 = max(1, i-contextLines+1)
				hunkStart2 = max(1, j-contextLines+1)
				// Add leading context
				for k := max(0, i-contextLines); k < i; k++ {
					if k < len(lines1) {
						hunkLines = append(hunkLines, " "+lines1[k])
						hunkLen1++
						hunkLen2++
					}
				}
			}
			pendingContext = nil
			hunkLines = append(hunkLines, "-"+lines1[i])
			hunkLen1++
			i++
		} else if j < len(lines2) {
			// Line added
			if len(hunkLines) == 0 {
				hunkStart1 = max(1, i-contextLines+1)
				hunkStart2 = max(1, j-contextLines+1)
				// Add leading context
				for k := max(0, i-contextLines); k < i; k++ {
					if k < len(lines1) {
						hunkLines = append(hunkLines, " "+lines1[k])
						hunkLen1++
						hunkLen2++
					}
				}
			}
			pendingContext = nil
			hunkLines = append(hunkLines, "+"+lines2[j])
			hunkLen2++
			j++
		}
	}

	flushHunk()
	return result.String()
}

// maxDiffEdits is after how many lines that differ myersLCS settles on the
// best it has so far and goes on from there, which bounds its memory at 16 MiB
// and its time. A diff with more can be longer than it must be.
const maxDiffEdits = 2000

// computeLCS computes a common subsequence of two string slices, which is the
// longest unless they differ in more than maxDiffEdits lines.
func computeLCS(a, b []string) []string {
	return boundedLCS(a, b, maxDiffEdits)
}

func boundedLCS(a, b []string, maxEdits int) []string {
	var lcs []string
	for len(a) > 0 && len(b) > 0 {
		lines, x, y := myersLCS(a, b, min(len(a)+len(b), maxEdits))
		lcs = append(lcs, lines...)
		a, b = a[x:], b[y:]
	}
	return lcs
}

// myersLCS compares the start of a and b, up to a[x] and b[y], with at most
// limit edits: Myers, "An O(ND) Difference Algorithm and Its Variations".
func myersLCS(a, b []string, limit int) (lines []string, x, y int) {
	// furthest[limit+1+k] is how far into a the paths on diagonal k get, and
	// trace[d][d+k] is that after d edits.
	furthest := make([]int32, 2*limit+3)
	var trace [][]int32
	edits := 0 // to x and y
	for d := 0; d <= limit; d++ {
		for k := -d; k <= d; k += 2 {
			at := limit + 1 + k
			i := 0
			if k == -d || k != d && furthest[at-1] < furthest[at+1] {
				i = int(furthest[at+1])
			} else {
				i = int(furthest[at-1]) + 1
			}
			for i < len(a) && i-k < len(b) && a[i] == b[i-k] {
				i++
			}
			furthest[at] = int32(i)
			if i <= len(a) && i-k <= len(b) && 2*i-k > x+y {
				x, y, edits = i, i-k, d
			}
		}
		if x == len(a) && y == len(b) {
			break
		}
		trace = append(trace, slices.Clone(furthest[limit+1-d:limit+2+d]))
	}
	return commonLines(a, x, y, trace[:edits]), x, y
}

// commonLines walks the trace of myersLCS back from a[x] and b[y].
func commonLines(a []string, x, y int, trace [][]int32) []string {
	var lines []string
	for d := len(trace); d > 0; d-- {
		before, k := trace[d-1], x-y
		from := k - 1
		if k == -d || k != d && before[d-1+k-1] < before[d-1+k+1] {
			from = k + 1
		}
		fromX := int(before[d-1+from])
		for x > fromX && y > fromX-from {
			x, y = x-1, y-1
			lines = append(lines, a[x])
		}
		x, y = fromX, fromX-from
	}
	for ; x > 0; x-- {
		lines = append(lines, a[x-1])
	}
	slices.Reverse(lines)
	return lines
}

// extractHooks extracts hook information from a release
func extractHooks(conn *k8s.Connection, rel *release.Release) []HelmHook {
	if rel.Hooks == nil {
		return []HelmHook{}
	}

	hooks := make([]HelmHook, 0, len(rel.Hooks))
	for _, h := range rel.Hooks {
		namespace := rel.Namespace
		for _, ref := range parseManifestResources(conn, h.Manifest, rel.Namespace) {
			if ref.Name == h.Name && strings.EqualFold(ref.Kind, h.Kind) {
				namespace = ref.Namespace
				break
			}
		}

		events := make([]string, 0, len(h.Events))
		for _, e := range h.Events {
			events = append(events, string(e))
		}
		deletePolicies := make([]string, 0, len(h.DeletePolicies))
		for _, p := range h.DeletePolicies {
			deletePolicies = append(deletePolicies, string(p))
		}
		outputLogPolicies := make([]string, 0, len(h.OutputLogPolicies))
		for _, p := range h.OutputLogPolicies {
			outputLogPolicies = append(outputLogPolicies, string(p))
		}

		hook := HelmHook{
			Name:              h.Name,
			Namespace:         namespace,
			Kind:              h.Kind,
			Path:              h.Path,
			ManifestDigest:    manifestDigest(h.Manifest),
			Events:            events,
			Weight:            h.Weight,
			DeletePolicies:    deletePolicies,
			OutputLogPolicies: outputLogPolicies,
		}

		// Add status if available
		if h.LastRun.Phase != "" {
			hook.Status = string(h.LastRun.Phase)
			if !h.LastRun.StartedAt.Time.IsZero() {
				startedAt := h.LastRun.StartedAt.Time
				hook.StartedAt = &startedAt
			}
			if !h.LastRun.CompletedAt.Time.IsZero() {
				completedAt := h.LastRun.CompletedAt.Time
				hook.CompletedAt = &completedAt
			}
		}

		hooks = append(hooks, hook)
	}

	return hooks
}

func manifestDigest(manifest string) string {
	trimmed := strings.TrimSpace(manifest)
	if trimmed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return fmt.Sprintf("%x", sum)
}

func extractHookDiagnostics(hooks []HelmHook) []HookDiagnostic {
	var out []HookDiagnostic
	for _, h := range hooks {
		phase := strings.ToLower(h.Status)
		if phase != "failed" && phase != "running" {
			continue
		}
		diag := HookDiagnostic{
			Name:      h.Name,
			Namespace: h.Namespace,
			Kind:      h.Kind,
			Events:    h.Events,
			Phase:     h.Status,
			Message:   fmt.Sprintf("Helm hook %q last ran with phase %q.", h.Name, h.Status),
		}
		if len(h.DeletePolicies) > 0 {
			diag.EvidenceUnavailable = true
			diag.EvidenceUnavailableReason = fmt.Sprintf("Hook delete policies may remove the Job/Pod evidence: %s.", strings.Join(h.DeletePolicies, ", "))
		}
		out = append(out, diag)
	}
	return out
}

// extractReadme extracts the README content from chart files
func extractReadme(rel *release.Release) string {
	if rel.Chart == nil || rel.Chart.Files == nil {
		return ""
	}

	// Look for README.md (case-insensitive)
	for _, f := range rel.Chart.Files {
		name := strings.ToLower(f.Name)
		if name == "readme.md" || name == "readme.txt" || name == "readme" {
			return string(f.Data)
		}
	}

	return ""
}

// extractDependencies extracts chart dependencies
func extractDependencies(rel *release.Release) []ChartDependency {
	if rel.Chart == nil || rel.Chart.Metadata == nil || rel.Chart.Metadata.Dependencies == nil {
		return []ChartDependency{}
	}

	deps := make([]ChartDependency, 0, len(rel.Chart.Metadata.Dependencies))
	for _, d := range rel.Chart.Metadata.Dependencies {
		dep := ChartDependency{
			Name:       d.Name,
			Version:    d.Version,
			Repository: d.Repository,
			Condition:  d.Condition,
			Enabled:    d.Enabled,
		}
		deps = append(deps, dep)
	}

	return deps
}

// CheckForUpgrade checks if a newer version of the chart is available in configured repos
func (c *Client) CheckForUpgrade(namespace, name string) (*UpgradeInfo, error) {
	return c.checkForUpgrade(context.Background(), namespace, name, nil)
}

// CheckForUpgradeAsUser is CheckForUpgrade with K8s impersonation on the
// release read.
func (c *Client) CheckForUpgradeAsUser(ctx context.Context, namespace, name string, user *pkgauth.User) (*UpgradeInfo, error) {
	return c.checkForUpgrade(ctx, namespace, name, user)
}

func (c *Client) checkForUpgrade(ctx context.Context, namespace, name string, user *pkgauth.User) (*UpgradeInfo, error) {
	var actionConfig *action.Configuration
	var err error
	if user != nil {
		actionConfig, err = c.actionConfigForRequest(ctx, namespace, user)
	} else {
		actionConfig, err = c.getActionConfig(namespace)
	}
	if err != nil {
		return nil, err
	}

	op, err := releaseReadContext(actionConfig, name)
	if err != nil {
		return nil, err
	}
	rel := op.Latest
	if rel.Chart == nil || rel.Chart.Metadata == nil {
		return nil, fmt.Errorf("release has no usable chart metadata")
	}
	info := &UpgradeInfo{CurrentVersion: rel.Chart.Metadata.Version}
	source, issue, message := upgradeSourceState(op)
	if issue != "" {
		markUpgradeSourceIssue(info, issue, message)
		return info, nil
	}
	if !c.applyRecordedUpgrade(info, *source, rel.Chart.Metadata.Name, rel.Chart.Metadata.Version, nil) {
		markUpgradeSourceIssue(info, UpgradeSourceIssueUnavailable, recordedSourceUnavailableMessage)
	}
	return info, nil
}

func markUpgradeSourceIssue(info *UpgradeInfo, issue UpgradeSourceIssue, message string) {
	info.Error = message
	info.SourceIssue = issue
	info.Untracked = issue == UpgradeSourceIssueUntracked
}

// AvailableVersions is AvailableVersionsAsUser without impersonation.
func (c *Client) AvailableVersions(namespace, name string) ([]string, error) {
	return c.availableVersions(context.Background(), namespace, name, nil)
}

// AvailableVersionsAsUser returns the newest-first list of chart versions a
// release could be upgraded (or downgraded) to, resolved from its source — the
// matching classic repo's index or, failing that, a registered OCI source. Lets
// the upgrade dialog offer a specific target version instead of only "latest".
// Returns an empty list (not an error) when the source can't be determined; the
// dialog then falls back to latest-only.
func (c *Client) AvailableVersionsAsUser(ctx context.Context, namespace, name string, user *pkgauth.User) ([]string, error) {
	return c.availableVersions(ctx, namespace, name, user)
}

func (c *Client) availableVersions(ctx context.Context, namespace, name string, user *pkgauth.User) ([]string, error) {
	var actionConfig *action.Configuration
	var err error
	if user != nil {
		actionConfig, err = c.actionConfigForRequest(ctx, namespace, user)
	} else {
		actionConfig, err = c.getActionConfig(namespace)
	}
	if err != nil {
		return nil, err
	}

	op, err := releaseReadContext(actionConfig, name)
	if err != nil {
		return nil, err
	}
	source, issue, _ := upgradeSourceState(op)
	if issue != "" {
		return nil, nil
	}
	return c.sourceVersions(*source, op.Latest.Chart.Metadata.Name)
}

// maxAvailableVersions bounds the version list returned to the upgrade dialog.
// Some charts publish hundreds of versions; the newest N covers realistic upgrade
// targets without an unwieldy dropdown or a large payload. The list is already
// sorted newest-first, so this keeps the most relevant versions.
const maxAvailableVersions = 50

func capVersions(versions []string) []string {
	if len(versions) > maxAvailableVersions {
		return versions[:maxAvailableVersions]
	}
	return versions
}

// sortVersionsDesc returns versions sorted newest-first by semver.
func sortVersionsDesc(versions []string) []string {
	out := slices.Clone(versions)
	sort.SliceStable(out, func(i, j int) bool { return compareVersions(out[i], out[j]) > 0 })
	return out
}

// multiTenantSuffixes are two-label hosts where the registered-domain
// fallback would produce false positives (every project hosts on the same
// suffix). We treat the full host as the matching unit instead.
var multiTenantSuffixes = map[string]bool{
	"github.io": true,
	"gitlab.io": true,
}

// registeredDomain returns the last two host labels (e.g. "charts.bitnami.com"
// → "bitnami.com"), used as a fallback for source-affinity matching. Returns
// "" for IP literals and for known multi-tenant suffixes (github.io etc.)
// where the last two labels would collapse unrelated projects together.
func registeredDomain(host string) string {
	if host == "" || net.ParseIP(host) != nil {
		return ""
	}
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		return ""
	}
	candidate := parts[len(parts)-2] + "." + parts[len(parts)-1]
	if multiTenantSuffixes[candidate] {
		return ""
	}
	return candidate
}

// compareVersions compares two semver strings
// Returns: 1 if v1 > v2, -1 if v1 < v2, 0 if equal
func compareVersions(v1, v2 string) int {
	sv1, err1 := semver.NewVersion(v1)
	sv2, err2 := semver.NewVersion(v2)

	// If both parse, use proper semver comparison (handles prereleases correctly)
	if err1 == nil && err2 == nil {
		return sv1.Compare(sv2)
	}

	// Fallback: lexicographic comparison for non-semver strings
	if v1 > v2 {
		return 1
	}
	if v1 < v2 {
		return -1
	}
	return 0
}

func (c *Client) rollbackWithProgressUsing(actionConfig *action.Configuration, name string, revision int, progressCh chan<- InstallProgress) error {
	sendProgress := progressSender(progressCh)
	sendProgress("preparing", fmt.Sprintf("Preparing rollback of %s to revision %d...", name, revision), "")
	sendProgress("rolling-back", fmt.Sprintf("Rolling back %s to revision %d...", name, revision), "")
	if err := c.rollbackWith(actionConfig, name, revision); err != nil {
		return err
	}
	sendProgress("complete", fmt.Sprintf("Successfully rolled back %s to revision %d", name, revision), "")
	return nil
}

func useReleaseTargetNamespace(cfg *action.Configuration, name string) error {
	rel, err := cfg.Releases.Last(name)
	if err != nil {
		return err
	}
	// Storage retains its namespace; only the Kubernetes object builder changes.
	if client, ok := cfg.KubeClient.(*kube.Client); ok {
		client.Namespace = rel.Namespace
	}
	return nil
}

func (c *Client) rollbackWith(actionConfig *action.Configuration, name string, revision int) error {
	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return err
	}

	rollbackAction := action.NewRollback(actionConfig)
	rollbackAction.Version = revision
	rollbackAction.Timeout = 120 * time.Second

	if err := rollbackAction.Run(name); err != nil {
		return fmt.Errorf("rollback failed: %w", err)
	}

	return nil
}

// UninstallAsUser removes a release with K8s impersonation.
func (c *Client) UninstallAsUser(ctx context.Context, namespace, name string, user *pkgauth.User) error {
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return err
	}
	return c.uninstallWith(actionConfig, name)
}

func (c *Client) uninstallWith(actionConfig *action.Configuration, name string) error {
	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return err
	}

	uninstallAction := action.NewUninstall(actionConfig)
	uninstallAction.Timeout = 120 * time.Second

	_, err := uninstallAction.Run(name)
	if err != nil {
		return fmt.Errorf("uninstall failed: %w", err)
	}

	return nil
}

// Upgrade upgrades a release to a new version
func (c *Client) Upgrade(namespace, name, targetVersion, repositoryName string) error {
	return c.UpgradeWithProgress(namespace, name, targetVersion, repositoryName, nil)
}

// UpgradeWithProgress upgrades a release with progress reporting via a channel.
// If progressCh is nil, progress messages are silently discarded.
func (c *Client) UpgradeWithProgress(namespace, name, targetVersion, repositoryName string, progressCh chan<- InstallProgress) error {
	sendProgress := progressSender(progressCh)
	sendProgress("preparing", fmt.Sprintf("Getting current release %s...", name), "")

	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return err
	}
	return c.upgradeWith(actionConfig, name, targetVersion, repositoryName, sendProgress)
}

// UpgradeWithProgressAsUser upgrades a release with K8s impersonation and progress reporting.
func (c *Client) UpgradeWithProgressAsUser(namespace, name, targetVersion, repositoryName string, user *pkgauth.User, progressCh chan<- InstallProgress) error {
	sendProgress := progressSender(progressCh)
	sendProgress("preparing", fmt.Sprintf("Getting current release %s...", name), "")

	actionConfig, err := c.getActionConfigForUser(namespace, user)
	if err != nil {
		return err
	}
	return c.upgradeWith(actionConfig, name, targetVersion, repositoryName, sendProgress)
}

// UpgradeAsUser upgrades a release with K8s impersonation.
func (c *Client) UpgradeAsUser(namespace, name, targetVersion, repositoryName string, user *pkgauth.User) error {
	actionConfig, err := c.getActionConfigForUser(namespace, user)
	if err != nil {
		return err
	}
	noop := func(phase, message, detail string) {}
	return c.upgradeWith(actionConfig, name, targetVersion, repositoryName, noop)
}

// UpgradeWithValuesProgress upgrades a release to a target version applying the
// supplied user values (WYSIWYG), reporting progress via a channel.
func (c *Client) UpgradeWithValuesProgress(namespace, name, targetVersion, repositoryName string, newValues map[string]any, progressCh chan<- InstallProgress) error {
	sendProgress := progressSender(progressCh)
	sendProgress("preparing", fmt.Sprintf("Getting current release %s...", name), "")

	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return err
	}
	return c.upgradeWithValues(actionConfig, name, targetVersion, repositoryName, newValues, sendProgress)
}

// UpgradeWithValuesProgressAsUser upgrades a release to a target version applying
// the supplied user values with K8s impersonation and progress reporting.
func (c *Client) UpgradeWithValuesProgressAsUser(namespace, name, targetVersion, repositoryName string, newValues map[string]any, user *pkgauth.User, progressCh chan<- InstallProgress) error {
	sendProgress := progressSender(progressCh)
	sendProgress("preparing", fmt.Sprintf("Getting current release %s...", name), "")

	actionConfig, err := c.getActionConfigForUser(namespace, user)
	if err != nil {
		return err
	}
	return c.upgradeWithValues(actionConfig, name, targetVersion, repositoryName, newValues, sendProgress)
}

func progressSender(progressCh chan<- InstallProgress) func(phase, message, detail string) {
	return func(phase, message, detail string) {
		if progressCh == nil {
			return
		}
		select {
		case progressCh <- InstallProgress{Phase: phase, Message: message, Detail: detail}:
		default:
		}
	}
}

func (c *Client) upgradeWith(actionConfig *action.Configuration, name, targetVersion, repositoryName string, sendProgress func(phase, message, detail string)) error {
	// First, get the current release to find chart info
	getAction := action.NewGet(actionConfig)
	rel, err := getAction.Run(name)
	if err != nil {
		return fmt.Errorf("failed to get current release: %w", err)
	}

	source, sourceErr := c.normalUpgradeSource(actionConfig, rel, repositoryName)
	if sourceErr != nil {
		return sourceErr
	}
	targetChart, err := c.chartForUpgradeTarget(actionConfig, rel, targetVersion, repositoryName, sendProgress)
	if err != nil {
		return err
	}

	// Create upgrade action — don't use Wait=true because Radar already
	// shows real-time resource status via SSE. Waiting blocks the dialog
	// for minutes with zero feedback; users can monitor the rollout in the UI.
	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return err
	}

	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = rel.Namespace
	upgradeAction.Timeout = 120 * time.Second
	upgradeAction.Labels = boundChartSourceLabels(rel.Labels, source, targetChart)
	// Reset to the new chart's defaults, then re-merge the user's previously-supplied
	// values on top — preserves their overrides while picking up the new chart's new
	// default keys. Plain ReuseValues keeps the old merged values and can render nil
	// for keys a newer chart added (a cross-version upgrade footgun).
	upgradeAction.ResetThenReuseValues = true

	sendProgress("upgrading", fmt.Sprintf("Applying %s %s...", rel.Chart.Metadata.Name, targetVersion), "")

	// Run the upgrade
	if err := releaseSourceUnchanged(actionConfig, rel); err != nil {
		return err
	}
	_, err = upgradeAction.Run(name, targetChart, rel.Config)
	if err != nil {
		return fmt.Errorf("upgrade failed: %w", err)
	}

	sendProgress("complete", fmt.Sprintf("Successfully upgraded %s to %s", name, targetVersion), "")
	return nil
}

// upgradeWithValues upgrades a release to a target chart version applying exactly
// the supplied user values (WYSIWYG — ResetValues, no merge with prior overrides).
// The plain upgradeWith path keeps ResetThenReuseValues for the blind carry-over case.
func (c *Client) upgradeWithValues(actionConfig *action.Configuration, name, targetVersion, repositoryName string, newValues map[string]any, sendProgress func(phase, message, detail string)) error {
	_, _, err := c.runValuesUpgrade(actionConfig, name, targetVersion, repositoryName, newValues, valuesUpgradeOptions{replace: true}, sendProgress)
	return err
}

type valuesUpgradeOptions struct {
	replace          bool
	dryRun           bool
	allowStoredChart bool
	expectedRevision int
}

func (c *Client) runValuesUpgrade(actionConfig *action.Configuration, name, targetVersion, repositoryName string, newValues map[string]any, options valuesUpgradeOptions, sendProgress func(phase, message, detail string)) (before, after *release.Release, err error) {
	started := false
	defer func() {
		if err != nil && !started {
			err = &OperationPreflightError{Err: err}
		}
	}()

	op, err := releaseContext(actionConfig, name)
	if err != nil {
		return nil, nil, fmt.Errorf("read release before upgrade: %w", err)
	}
	rel := op.Latest
	if options.expectedRevision != 0 && rel.Version != options.expectedRevision {
		return nil, nil, fmt.Errorf("release is now revision %d, expected %d; inspect it and preview again", rel.Version, options.expectedRevision)
	}
	if !options.replace {
		if newValues == nil {
			newValues = map[string]any{}
		}
		if err := validateOverrideReplacement(op.Baseline.Config, newValues); err != nil {
			return nil, nil, err
		}
	}
	if rel.Chart == nil || rel.Chart.Metadata == nil || op.Baseline.Chart == nil || op.Baseline.Chart.Metadata == nil {
		return nil, nil, fmt.Errorf("release has no usable stored chart; ask an operator to recover it")
	}
	if failedSourceChange(op) {
		return nil, nil, errSourceRequired
	}
	if targetVersion == "" {
		if rel.Chart.Metadata.Version != op.Baseline.Chart.Metadata.Version || chartSourceBinding(rel.Chart) != chartSourceBinding(op.Baseline.Chart) {
			return nil, nil, fmt.Errorf("latest revision %d uses chart %s with different version or content from deployed baseline revision %d (%s); choose an exact version to retry, or explicitly rollback to revision %d before editing values", rel.Version, rel.Chart.Metadata.Version, op.Baseline.Version, op.Baseline.Chart.Metadata.Version, op.Baseline.Version)
		}
		targetVersion = rel.Chart.Metadata.Version
	}

	var source *ChartSourceCandidate
	if options.allowStoredChart && targetVersion == rel.Chart.Metadata.Version && repositoryName == "" && validateStoredChartDependencyBodies(rel.Chart, rel, op.Baseline) == nil {
		if confirmed, ok := confirmedChartSource(rel); ok {
			source = confirmed
		}
	} else {
		source, err = c.normalUpgradeSource(actionConfig, rel, repositoryName)
		if err != nil {
			return nil, nil, err
		}
	}
	targetChart, err := c.chartForUpgradeTarget(actionConfig, rel, targetVersion, repositoryName, sendProgress)
	if err != nil {
		return nil, nil, err
	}

	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return nil, nil, err
	}

	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = rel.Namespace
	upgradeAction.Timeout = 120 * time.Second
	if source != nil {
		upgradeAction.Labels = boundChartSourceLabels(rel.Labels, source, targetChart)
	}
	upgradeAction.ResetValues = options.replace
	upgradeAction.ResetThenReuseValues = !options.replace
	if options.dryRun {
		upgradeAction.DryRun = true
		upgradeAction.DryRunOption = "server"
	}

	sendProgress("upgrading", fmt.Sprintf("Applying %s %s...", rel.Chart.Metadata.Name, targetVersion), "")

	if err := releaseSourceUnchanged(actionConfig, rel); err != nil {
		return nil, nil, err
	}
	started = true
	next, err := upgradeAction.Run(name, targetChart, newValues)
	if err != nil {
		return nil, nil, fmt.Errorf("upgrade failed: %w", err)
	}

	sendProgress("complete", fmt.Sprintf("Successfully upgraded %s to %s", name, targetVersion), "")
	return op.Baseline, next, nil
}

func (c *Client) chartForUpgradeTarget(actionConfig *action.Configuration, rel *release.Release, targetVersion, repositoryName string, sendProgress func(phase, message, detail string)) (*chart.Chart, error) {
	return c.chartForUpgradeTargetWithLoader(actionConfig, rel, targetVersion, repositoryName, sendProgress, c.loadTargetChart)
}

type targetChartLoader func(*action.Configuration, *release.Release, string, string, func(string, string, string)) (*chart.Chart, error)

// chartForUpgradeTargetWithLoader returns a chart that is safe to render. Helm's
// stored release representation does not serialize Chart.dependencies, so an
// umbrella release can retain dependency declarations in Chart.yaml while all
// child chart bodies are absent. Reusing that object for a same-version values
// operation renders only the parent and makes the resulting upgrade destructive.
//
// A complete in-memory release chart remains reusable. An incomplete one is
// reconstructed through the same configured-source resolver used by upgrades,
// pinned to the installed chart version. The loaded chart is checked again so a
// source package that merely declares (but does not vendor) dependencies fails
// closed.
func (c *Client) chartForUpgradeTargetWithLoader(actionConfig *action.Configuration, rel *release.Release, targetVersion, repositoryName string, sendProgress func(phase, message, detail string), load targetChartLoader) (*chart.Chart, error) {
	if rel == nil || rel.Chart == nil || rel.Chart.Metadata == nil {
		return nil, fmt.Errorf("release has no usable chart metadata")
	}

	currentVersion := rel.Chart.Metadata.Version
	if targetVersion == "" {
		targetVersion = currentVersion
	}

	evidence := []*release.Release{rel}
	if actionConfig != nil {
		op, err := releaseReadContext(actionConfig, rel.Name)
		if err != nil {
			return nil, err
		}
		evidence = append(evidence, op.Baseline)
	}

	reconstructingStoredChart := false
	if targetVersion == currentVersion {
		if err := validateStoredChartDependencyBodies(rel.Chart, evidence...); err == nil {
			return rel.Chart, nil
		}
		reconstructingStoredChart = true
	}

	loaded, err := load(actionConfig, rel, targetVersion, repositoryName, sendProgress)
	if err != nil {
		if errors.Is(err, errSourceRequired) || errors.Is(err, errChartDigest) {
			return nil, err
		}
		if reconstructingStoredChart {
			return nil, fmt.Errorf("cannot edit values for this release: Radar could not rebuild the full chart. This release has subcharts, and Helm does not store their contents, so Radar has to fetch %s version %s again - and no configured Helm repository has it. Add the repository this release was installed from, then try again. Applying without the subcharts would delete the resources they created: %w", rel.Chart.Metadata.Name, targetVersion, err)
		}
		return nil, err
	}
	if err := validateChartDependencyBodies(loaded); err != nil {
		return nil, fmt.Errorf("cannot use chart %s version %s: the package declares subcharts but does not include them, so rendering it would delete the resources those subcharts created. The chart needs fixing where it is published: %w", rel.Chart.Metadata.Name, targetVersion, err)
	}
	if reconstructingStoredChart {
		if err := validateStoredChartDependencyBodies(loaded, evidence...); err != nil {
			return nil, fmt.Errorf("reconstructed chart still lacks previously rendered subcharts: %w", err)
		}
		if err := storedChartMatchesReconstructed(rel.Chart, loaded); err != nil {
			return nil, fmt.Errorf("cannot edit values for this release: Radar found %s version %s in a configured Helm repository, but that copy does not match the chart this release was installed from, so applying it could replace your release with a different chart. Add the repository this release came from so Radar can pick the right one: %w", rel.Chart.Metadata.Name, targetVersion, err)
		}
	}
	return loaded, nil
}

// storedChartMatchesReconstructed compares the parent chart we downloaded against
// the parent chart Helm has stored for the release.
//
// Reconstruction resolves by chart name and version through the configured
// sources. The values-apply path supplies no repository hint at all, and the
// resolver accepts a sole candidate, so on a cluster where more than one source
// publishes the same name and version it can return a chart that is not the one
// the release was installed from - and then apply it. Release storage drops the
// dependency bodies but keeps the parent's own templates and values, so the
// stored chart is trustworthy ground truth for exactly the comparison that
// catches this.
//
// Scoped to reconstruction on purpose. A real version upgrade is expected to
// bring different parent content, so this must not run on that path.
//
// Only the parent's templates and values schema are compared, and that is a
// deliberate ceiling rather than an oversight. Helm rewrites a chart on its way
// into release storage, so most of what storage keeps cannot be compared against
// a freshly downloaded package of the same chart:
//
//   - Dependency.Name is replaced by the alias, so a chart declaring redis twice
//     as cache-a and cache-b is stored as two dependencies named cache-a and
//     cache-b, matching neither declaration in the package
//   - Dependency.Enabled is set while conditions are resolved
//   - subchart defaults and a global key are coalesced into the parent's Values
//
// Comparing any of those rejects ordinary umbrella releases. The residual gap is
// real: two charts sharing a name, a version, their parent templates and their
// schema still compare equal while carrying different subchart bodies. Closing
// it needs recorded provenance of where the release was installed from, not a
// better fingerprint of a chart Helm has already altered.
func storedChartMatchesReconstructed(stored, loaded *chart.Chart) error {
	if stored == nil || loaded == nil {
		return fmt.Errorf("chart missing for comparison")
	}
	if err := filesMatch("parent template", stored.Templates, loaded.Templates); err != nil {
		return err
	}
	if !bytes.Equal(stored.Schema, loaded.Schema) {
		return fmt.Errorf("values schema differs from the installed release")
	}
	return nil
}

func filesMatch(label string, stored, loaded []*chart.File) error {
	storedByName := filesByName(stored)
	loadedByName := filesByName(loaded)
	if len(storedByName) != len(loadedByName) {
		return fmt.Errorf("installed release has %d %ss, resolved chart has %d", len(storedByName), label, len(loadedByName))
	}
	names := make([]string, 0, len(storedByName))
	for name := range storedByName {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		loadedBody, ok := loadedByName[name]
		if !ok {
			return fmt.Errorf("resolved chart is missing %s %q", label, name)
		}
		if !bytes.Equal(storedByName[name], loadedBody) {
			return fmt.Errorf("%s %q differs from the installed release", label, name)
		}
	}
	return nil
}

func filesByName(files []*chart.File) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for _, f := range files {
		if f == nil {
			continue
		}
		out[f.Name] = f.Data
	}
	return out
}

func canonicalMatch(label string, stored, loaded any) error {
	storedJSON, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("could not compare %s of the installed release: %w", label, err)
	}
	loadedJSON, err := json.Marshal(loaded)
	if err != nil {
		return fmt.Errorf("could not compare %s of the resolved chart: %w", label, err)
	}
	if !bytes.Equal(storedJSON, loadedJSON) {
		return fmt.Errorf("%s differ from the installed release", label)
	}
	return nil
}

// validateStoredChartDependencyBodies also checks rendered provenance: Helm permits
// undeclared vendored subcharts, but release storage drops all child chart bodies.
// Both latest and deployed manifests matter after a failed upgrade.
func validateStoredChartDependencyBodies(ch *chart.Chart, releases ...*release.Release) error {
	if err := validateChartDependencyBodies(ch); err != nil {
		return err
	}
	paths := []string{}
	for _, rel := range releases {
		if rel == nil {
			continue
		}
		// A deliberate version change may remove subcharts. Evidence from another
		// version cannot require the target chart to keep those dependencies.
		if rel.Chart != nil && rel.Chart.Metadata != nil && rel.Chart.Metadata.Version != ch.Metadata.Version {
			continue
		}
		for _, line := range strings.Split(rel.Manifest, "\n") {
			if strings.HasPrefix(line, "# Source: ") {
				paths = append(paths, strings.TrimSpace(strings.TrimPrefix(line, "# Source: ")))
			}
		}
		for _, hook := range rel.Hooks {
			if hook != nil {
				paths = append(paths, hook.Path)
			}
		}
	}
	for _, source := range paths {
		parts := strings.Split(source, "/")
		node := ch
		for i := 1; i+1 < len(parts) && parts[i] == "charts"; i += 2 {
			var child *chart.Chart
			for _, candidate := range node.Dependencies() {
				if candidate == nil || candidate.Metadata == nil {
					continue
				}
				matches := candidate.Metadata.Name == parts[i+1]
				for _, declared := range node.Metadata.Dependencies {
					if declared != nil && declared.Alias == parts[i+1] && declared.Name == candidate.Metadata.Name {
						matches = true
					}
				}
				if matches {
					child = candidate
					break
				}
			}
			if child == nil {
				return fmt.Errorf("previously rendered dependency body %q is missing", strings.Join(parts[:i+2], "/"))
			}
			node = child
		}
	}
	return nil
}

// validateChartDependencyBodies verifies that every dependency declared by each
// chart in the tree has a corresponding loaded chart body. Alias names are
// accepted because Helm rewrites an aliased child name while processing values.
//
// A body satisfies every declaration that names it and is deliberately not
// consumed by the first match. Helm vendors one directory per chart name, so a
// chart declaring the same subchart twice under two aliases legitimately ships
// fewer bodies than declarations; chartutil.ProcessDependencies clones the body
// per alias at render time. Consuming a body would reject such a chart as
// incomplete, and since this selection path also serves ordinary upgrades and
// upgrade preview, that rejection would reach every operation on it.
func validateChartDependencyBodies(ch *chart.Chart) error {
	if ch == nil || ch.Metadata == nil {
		return fmt.Errorf("chart metadata is missing")
	}

	children := ch.Dependencies()
	for _, declared := range ch.Metadata.Dependencies {
		if declared == nil {
			continue
		}
		found := false
		for _, child := range children {
			if child == nil || child.Metadata == nil {
				continue
			}
			if child.Metadata.Name == declared.Name || (declared.Alias != "" && child.Metadata.Name == declared.Alias) {
				found = true
				break
			}
		}
		if !found {
			name := declared.Name
			if declared.Alias != "" {
				name += " (alias " + declared.Alias + ")"
			}
			return fmt.Errorf("dependency body %q declared by chart %q is missing", name, ch.Metadata.Name)
		}
	}

	for _, child := range children {
		if err := validateChartDependencyBodies(child); err != nil {
			return err
		}
	}
	return nil
}

// loadTargetChart resolves, downloads and loads the chart for a target upgrade
// version, refusing a silent chart-swap (the resolved source must publish the
// same chart the release runs). Shared by the upgrade and preview paths so they
// resolve the target version identically.
func (c *Client) loadTargetChart(actionConfig *action.Configuration, rel *release.Release, targetVersion, repositoryName string, sendProgress func(phase, message, detail string)) (*chart.Chart, error) {
	source, err := c.normalUpgradeSource(actionConfig, rel, repositoryName)
	if errors.Is(err, errSourceRequired) && targetVersion == rel.Chart.Metadata.Version {
		if recorded, ok := chartSourceFromRelease(rel); ok {
			if repositoryName != "" {
				configured := c.configuredRepositoryForSource(*recorded)
				if configured == nil || configured.Name != repositoryName {
					return nil, errSourceConflict
				}
			}
			loaded, _, loadErr := c.loadSourceChart(actionConfig, *recorded, rel.Chart.Metadata.Name, targetVersion)
			if loadErr != nil {
				return nil, loadErr
			}
			if chartSourceBinding(loaded) != chartSourceBinding(rel.Chart) {
				return nil, errSourceRequired
			}
			return loaded, nil
		}
	}
	if err != nil {
		return nil, err
	}
	sendProgress("downloading", "Downloading from the recorded chart source...", "")
	ch, _, err := c.loadSourceChart(actionConfig, *source, rel.Chart.Metadata.Name, targetVersion)
	return ch, err
}

func isAbsoluteChartURL(path string) bool {
	return strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") || registry.IsOCI(path)
}

// resolveOCIChartURL accepts either a complete OCI chart reference or a
// registry/repository prefix. InstallWizard sends the selected repository URL
// and the chart name separately, so append the name only when it is not already
// the final path component.
func resolveOCIChartURL(source, chartName string) (string, error) {
	source = strings.TrimSuffix(strings.TrimSpace(source), "/")
	chartName = strings.Trim(strings.TrimSpace(chartName), "/")
	if !registry.IsOCI(source) {
		return "", fmt.Errorf("chart source %q is not an OCI reference", source)
	}
	if chartName == "" {
		return "", fmt.Errorf("chart name is empty")
	}
	chartPath := source
	lastSlash := strings.LastIndex(chartPath, "/")
	if lastSlash >= 0 {
		lastComponent := chartPath[lastSlash+1:]
		if selector := strings.IndexAny(lastComponent, ":@"); selector >= 0 {
			chartPath = chartPath[:lastSlash+1] + lastComponent[:selector]
		}
	}
	if strings.HasSuffix(chartPath, "/"+chartName) {
		return source, nil
	}
	return source + "/" + chartName, nil
}

// locateChartPath resolves one exact chart version. OCI pulls require a
// registry client explicitly; Radar builds it from Helm's existing registry
// credential store and never changes the configured OCI source inventory.
func (c *Client) locateChartPath(actionConfig *action.Configuration, chartURL, version string) (string, error) {
	if registry.IsOCI(chartURL) && version == "latest" {
		version = ""
	}
	if c.chartPathLocator != nil {
		return c.chartPathLocator(actionConfig, chartURL, version)
	}
	if actionConfig == nil {
		if k8s.ForceDisableSecretCollection {
			// Finding and downloading a chart never touches release storage,
			// so it doesn't need the storage-backed configuration Radar can't
			// build for itself with Secret collection off.
			actionConfig = new(action.Configuration)
		} else {
			var err error
			actionConfig, err = c.getActionConfig("")
			if err != nil {
				return "", err
			}
		}
	}
	locator := action.NewInstall(actionConfig)
	locator.Version = version
	if registry.IsOCI(chartURL) {
		registryClient, err := c.newRegistryClientForChartPull()
		if err != nil {
			return "", fmt.Errorf("failed to build OCI registry client: %w", err)
		}
		locator.SetRegistryClient(registryClient)
	}
	return locator.ChartPathOptions.LocateChart(chartURL, c.settings)
}

// BatchCheckUpgrades checks for upgrades for all releases at once (more efficient)
func (c *Client) BatchCheckUpgrades(ctx context.Context, namespace string) (*BatchUpgradeInfo, error) {
	return c.batchCheckUpgrades(ctx, namespace, nil)
}

// BatchCheckUpgradesAsUser is BatchCheckUpgrades with K8s impersonation on
// the release listing (the repo index reads are local-file only and don't
// touch K8s).
func (c *Client) BatchCheckUpgradesAsUser(ctx context.Context, namespace string, user *pkgauth.User) (*BatchUpgradeInfo, error) {
	return c.batchCheckUpgrades(ctx, namespace, user)
}

// BatchCheckUpgradesAcrossNamespaces is BatchCheckUpgradesAsUser over an explicit
// set of namespaces, merging the per-namespace maps. A nil slice means
// "cluster-wide". Mirrors ListReleasesAcrossNamespaces so the Helm view's
// upgrade checks degrade the same way for namespace-restricted identities. Keys
// are "storageNamespace/name" and namespaces are queried once each, so the merge
// can't collide.
//
// Upgrade info is best-effort enrichment layered on top of the release list, so
// forbidden namespaces are skipped and an all-forbidden result returns an empty
// map rather than an error — the release list itself is what surfaces the 403.
func (c *Client) BatchCheckUpgradesAcrossNamespaces(ctx context.Context, namespaces []string, user *pkgauth.User) (*BatchUpgradeInfo, error) {
	c, ctx = c.capture(ctx)
	if namespaces == nil {
		return c.BatchCheckUpgradesAsUser(ctx, "", user)
	}
	merged := &BatchUpgradeInfo{Releases: make(map[string]*UpgradeInfo)}
	for _, ns := range namespaces {
		info, err := c.BatchCheckUpgradesAsUser(ctx, ns, user)
		if err != nil {
			// Radar's refusal in its own namespace doesn't say "forbidden".
			if IsForbiddenError(err) || k8s.IsBlockedRefusal(err.Error()) {
				continue
			}
			return nil, err
		}
		for k, v := range info.Releases {
			merged.Releases[k] = v
		}
	}
	return merged, nil
}

func (c *Client) batchCheckUpgrades(ctx context.Context, namespace string, user *pkgauth.User) (*BatchUpgradeInfo, error) {
	c, ctx = c.capture(ctx)
	// Full *release.Release objects are needed (Chart.Metadata.Home/Sources
	// drive source-affinity disambiguation). The storage snapshot carries
	// them along with each release's storage namespace from one Secret list
	// that stops with ctx, which Helm's own list action can't do.
	client, err := c.storageClient(user)
	if err != nil {
		return nil, err
	}
	snapshot, err := helmReleaseStorageSnapshotWithClient(ctx, client, namespace)
	if err != nil {
		return nil, fmt.Errorf("failed to list helm releases: %w", err)
	}
	result := &BatchUpgradeInfo{Releases: make(map[string]*UpgradeInfo)}
	versionsBySource := make(map[string][]string)
	indexes := make(map[string]*repo.IndexFile)
	for _, rel := range snapshot.latest {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if rel.Chart == nil || rel.Chart.Metadata == nil {
			continue
		}
		info := &UpgradeInfo{CurrentVersion: rel.Chart.Metadata.Version}
		key := releaseUpgradeKey(rel, snapshot.storageNamespaces[releaseStorageKey(rel)])
		baseline := snapshot.deployed[releaseHistoryKey(rel)]
		if baseline == nil {
			baseline = rel
		}
		source, issue, message := upgradeSourceState(releaseSourceContext{rel, baseline})
		if issue != "" {
			markUpgradeSourceIssue(info, issue, message)
		} else {
			sourceKey := source.Type + "|" + source.URL + "|" + source.Reference + "|" + rel.Chart.Metadata.Name
			versions, cached := versionsBySource[sourceKey]
			if !cached {
				versions, _ = c.sourceVersionsWithIndexes(*source, rel.Chart.Metadata.Name, indexes)
				versionsBySource[sourceKey] = versions
			}
			if !c.applyRecordedVersions(info, *source, versions, rel.Chart.Metadata.Version) {
				markUpgradeSourceIssue(info, UpgradeSourceIssueUnavailable, recordedSourceUnavailableMessage)
			}
		}
		result.Releases[key] = info
	}
	return result, nil
}

// PreviewValuesChange previews the effect of new values on a release via dry-run.
// When targetVersion is non-empty and differs from the running chart version, the
// dry-run renders against that target chart instead of the current chart.
func (c *Client) PreviewValuesChange(namespace, name string, newValues map[string]any, targetVersion, repositoryName string) (*ValuesPreviewResponse, error) {
	actionConfig, err := c.getActionConfig(namespace)
	if err != nil {
		return nil, err
	}
	return c.previewValuesChangeWith(actionConfig, name, newValues, targetVersion, repositoryName)
}

func (c *Client) PreviewValuesChangeAsUser(ctx context.Context, namespace, name string, newValues map[string]any, targetVersion, repositoryName string, user *pkgauth.User) (*ValuesPreviewResponse, error) {
	actionConfig, err := c.actionConfigForRequest(ctx, namespace, user)
	if err != nil {
		return nil, err
	}
	return c.previewValuesChangeWith(actionConfig, name, newValues, targetVersion, repositoryName)
}

func (c *Client) previewValuesChangeWith(actionConfig *action.Configuration, name string, newValues map[string]any, targetVersion, repositoryName string) (*ValuesPreviewResponse, error) {
	// Get the current release
	getAction := action.NewGet(actionConfig)
	rel, err := getAction.Run(name)
	if err != nil {
		return nil, fmt.Errorf("failed to get current release: %w", err)
	}

	op, opErr := releaseContext(actionConfig, name)
	if opErr != nil {
		return nil, opErr
	}
	if failedSourceChange(op) {
		return nil, errSourceRequired
	}
	if targetVersion != "" || repositoryName != "" {
		if _, err := c.normalUpgradeSource(actionConfig, rel, repositoryName); err != nil {
			return nil, err
		}
	}
	// Get current user-supplied values
	currentValues := op.Baseline.Config

	// Get current manifest
	currentManifest := op.Baseline.Manifest

	noop := func(phase, message, detail string) {}
	previewChart, err := c.chartForUpgradeTarget(actionConfig, rel, targetVersion, repositoryName, noop)
	if err != nil {
		return nil, err
	}

	// Perform a dry-run upgrade with the new values
	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return nil, err
	}

	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = rel.Namespace
	upgradeAction.DryRun = true
	upgradeAction.DryRunOption = "client"
	upgradeAction.ResetValues = true // Use only the provided values, don't merge

	// Run the dry-run upgrade
	newRel, err := upgradeAction.Run(name, previewChart, newValues)
	if err != nil {
		return nil, fmt.Errorf("failed to preview values change: %w", err)
	}

	// Compute the manifest diff
	diff := computeDiff(currentManifest, newRel.Manifest, op.Baseline.Version, newRel.Version)

	return &ValuesPreviewResponse{
		CurrentValues: currentValues,
		NewValues:     newValues,
		ManifestDiff:  diff,
	}, nil
}

func (c *Client) applyValuesWith(actionConfig *action.Configuration, name string, newValues map[string]any) error {
	// Get the current release and reconstruct its exact installed chart when
	// Helm storage omitted vendored dependency bodies.
	getAction := action.NewGet(actionConfig)
	rel, err := getAction.Run(name)
	if err != nil {
		return fmt.Errorf("failed to get current release: %w", err)
	}
	op, opErr := releaseContext(actionConfig, name)
	if opErr != nil {
		return opErr
	}
	if failedSourceChange(op) {
		return errSourceRequired
	}
	noop := func(phase, message, detail string) {}
	applyChart, err := c.chartForUpgradeTarget(actionConfig, rel, "", "", noop)
	if err != nil {
		return err
	}

	// Create upgrade action — no Wait, Radar shows resource status in real-time
	if err := useReleaseTargetNamespace(actionConfig, name); err != nil {
		return err
	}

	upgradeAction := action.NewUpgrade(actionConfig)
	upgradeAction.Namespace = rel.Namespace
	upgradeAction.Timeout = 120 * time.Second
	if source, ok := confirmedChartSource(rel); ok {
		upgradeAction.Labels = boundChartSourceLabels(rel.Labels, source, applyChart)
	}
	upgradeAction.ResetValues = true // Use only the provided values, don't merge

	// Run the upgrade with the complete installed-version chart and new values.
	if err := releaseSourceUnchanged(actionConfig, rel); err != nil {
		return err
	}
	_, err = upgradeAction.Run(name, applyChart, newValues)
	if err != nil {
		return fmt.Errorf("failed to apply values: %w", err)
	}

	return nil
}

// ============================================================================
// Chart Browser Methods
// ============================================================================

// ListRepositories returns all configured Helm repositories
func (c *Client) ListRepositories() ([]HelmRepository, error) {
	repoFile := c.settings.RepositoryConfig
	f, err := repo.LoadFile(repoFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []HelmRepository{}, nil
		}
		return nil, fmt.Errorf("failed to load repo file: %w", err)
	}

	repos := make([]HelmRepository, 0, len(f.Repositories))
	cacheDir := c.settings.RepositoryCache

	for _, r := range f.Repositories {
		hr := HelmRepository{
			Name: r.Name,
			URL:  r.URL,
		}

		// Check index file for last updated time
		indexPath := filepath.Join(cacheDir, r.Name+"-index.yaml")
		if info, err := os.Stat(indexPath); err == nil {
			hr.LastUpdated = info.ModTime()
		}

		repos = append(repos, hr)
	}

	return repos, nil
}

// UpdateRepository updates the index for a specific repository
func (c *Client) UpdateRepository(repoName string) error {
	repoFile := c.settings.RepositoryConfig
	f, err := repo.LoadFile(repoFile)
	if err != nil {
		return fmt.Errorf("failed to load repo file: %w", err)
	}

	var repoEntry *repo.Entry
	for _, r := range f.Repositories {
		if r.Name == repoName {
			repoEntry = r
			break
		}
	}

	if repoEntry == nil {
		return fmt.Errorf("repository %s not found", repoName)
	}

	// Create chart repository and download index
	chartRepo, err := repo.NewChartRepository(repoEntry, c.repositoryGetters(repoEntry))
	if err != nil {
		return fmt.Errorf("failed to create chart repository %q: %s", repoName, repositoryRefreshErrorURL.ReplaceAllString(err.Error(), "<redacted>"))
	}

	if err := os.MkdirAll(c.settings.RepositoryCache, 0o755); err != nil {
		return fmt.Errorf("prepare repository cache: %w", err)
	}
	stageDir, err := os.MkdirTemp(c.settings.RepositoryCache, ".radar-repository-")
	if err != nil {
		return fmt.Errorf("stage repository index: %w", err)
	}
	defer os.RemoveAll(stageDir)
	chartRepo.CachePath = stageDir

	stagedIndex, err := chartRepo.DownloadIndexFile()
	if err != nil {
		return fmt.Errorf("failed to download index for repository %q: %s", repoName, repositoryRefreshErrorURL.ReplaceAllString(err.Error(), "<redacted>"))
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	current, err := repo.LoadFile(repoFile)
	if err != nil {
		return fmt.Errorf("reload repository configuration: %w", err)
	}
	if entry := current.Get(repoName); entry == nil || *entry != *repoEntry {
		return fmt.Errorf("%w: repository %q changed while refreshing; retry the request", errRepositoryConflict, repoName)
	}
	return publishStagedRepositoryCache(stageDir, stagedIndex, c.settings.RepositoryCache)
}

// SearchCharts searches for charts across all repositories
func (c *Client) SearchCharts(query string, allVersions bool) (*ChartSearchResult, error) {
	repoFile := c.settings.RepositoryConfig
	f, err := repo.LoadFile(repoFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &ChartSearchResult{Charts: []ChartInfo{}}, nil
		}
		return nil, fmt.Errorf("failed to load repo file: %w", err)
	}

	cacheDir := c.settings.RepositoryCache
	queryLower := strings.ToLower(query)

	var charts []ChartInfo
	seen := make(map[string]bool) // Track seen chart names (for !allVersions)

	for _, r := range f.Repositories {
		indexPath := filepath.Join(cacheDir, r.Name+"-index.yaml")
		indexFile, err := repo.LoadIndexFile(indexPath)
		if err != nil {
			continue
		}

		for chartName, versions := range indexFile.Entries {
			// Filter by query if provided
			if query != "" {
				nameLower := strings.ToLower(chartName)
				if !strings.Contains(nameLower, queryLower) {
					// Also check description
					matches := false
					for _, v := range versions {
						if strings.Contains(strings.ToLower(v.Description), queryLower) {
							matches = true
							break
						}
					}
					if !matches {
						continue
					}
				}
			}

			if allVersions {
				for _, v := range versions {
					charts = append(charts, chartVersionToInfo(v, r.Name))
				}
			} else {
				// Only include latest version
				key := r.Name + "/" + chartName
				if !seen[key] && len(versions) > 0 {
					seen[key] = true
					charts = append(charts, chartVersionToInfo(versions[0], r.Name))
				}
			}
		}
	}

	// Sort by name
	sort.Slice(charts, func(i, j int) bool {
		if charts[i].Repository != charts[j].Repository {
			return charts[i].Repository < charts[j].Repository
		}
		if charts[i].Name != charts[j].Name {
			return charts[i].Name < charts[j].Name
		}
		return compareVersions(charts[i].Version, charts[j].Version) > 0
	})

	return &ChartSearchResult{
		Charts: charts,
		Total:  len(charts),
	}, nil
}

// GetChartDetail returns detailed information about a specific chart version
func (c *Client) GetChartDetail(repoName, chartName, version string) (*ChartDetail, error) {
	if registry.IsOCI(repoName) {
		chartURL, err := resolveOCIChartURL(repoName, chartName)
		if err != nil {
			return nil, err
		}
		chartPath, err := c.locateChartPath(nil, chartURL, version)
		if err != nil {
			return nil, fmt.Errorf("failed to locate OCI chart: %w", err)
		}
		loadedChart, err := loader.Load(chartPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load OCI chart: %w", err)
		}
		return chartDetailFromChart(loadedChart, ChartInfo{
			Name:        loadedChart.Metadata.Name,
			Version:     loadedChart.Metadata.Version,
			AppVersion:  loadedChart.Metadata.AppVersion,
			Description: loadedChart.Metadata.Description,
			Icon:        loadedChart.Metadata.Icon,
			Repository:  repoName,
			Home:        loadedChart.Metadata.Home,
			Deprecated:  loadedChart.Metadata.Deprecated,
		}), nil
	}

	repoFile := c.settings.RepositoryConfig
	f, err := repo.LoadFile(repoFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load repo file: %w", err)
	}

	// Find the repository
	var repoEntry *repo.Entry
	for _, r := range f.Repositories {
		if r.Name == repoName {
			repoEntry = r
			break
		}
	}

	if repoEntry == nil {
		return nil, fmt.Errorf("repository %s not found", repoName)
	}

	// Load index
	cacheDir := c.settings.RepositoryCache
	indexPath := filepath.Join(cacheDir, repoName+"-index.yaml")
	indexFile, err := repo.LoadIndexFile(indexPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load index file: %w", err)
	}

	// Find the chart version
	versions, ok := indexFile.Entries[chartName]
	if !ok || len(versions) == 0 {
		return nil, fmt.Errorf("chart %s not found in repository %s", chartName, repoName)
	}

	var chartVersion *repo.ChartVersion
	if version == "" || version == "latest" {
		chartVersion = versions[0]
	} else {
		for _, v := range versions {
			if v.Version == version {
				chartVersion = v
				break
			}
		}
	}

	if chartVersion == nil {
		return nil, fmt.Errorf("version %s not found for chart %s", version, chartName)
	}

	// Download and load the chart to get README and values
	chartURL := chartVersion.URLs[0]
	if !isAbsoluteChartURL(chartURL) {
		chartURL = strings.TrimSuffix(repoEntry.URL, "/") + "/" + chartURL
	}

	var loadedChart *chart.Chart
	if registry.IsOCI(chartURL) {
		cp, locateErr := c.locateChartPath(nil, chartURL, chartVersion.Version)
		if locateErr != nil {
			return &ChartDetail{ChartInfo: chartVersionToInfo(chartVersion, repoName)}, nil
		}
		loadedChart, err = loadChartWithDigest(cp, chartVersion.Digest)
	} else {
		body, fetchErr := c.getRepositoryChart(repoEntry, chartURL)
		if fetchErr != nil {
			log.Printf("[helm] Could not download chart details for %s/%s; showing repository index information: %v", repoName, chartName, fetchErr)
			return &ChartDetail{ChartInfo: chartVersionToInfo(chartVersion, repoName)}, nil
		}
		if err := verifyChartDigest(body.Bytes(), chartVersion.Digest); err != nil {
			return nil, fmt.Errorf("chart %s version %s: %w", chartName, chartVersion.Version, withChartDigestGuidance(err, false))
		}
		loadedChart, err = loader.LoadArchive(body)
	}
	if err != nil {
		if errors.Is(err, errChartDigest) {
			return nil, fmt.Errorf("chart %s version %s: %w", chartName, chartVersion.Version, withChartDigestGuidance(err, false))
		}
		return &ChartDetail{ChartInfo: chartVersionToInfo(chartVersion, repoName)}, nil
	}

	return chartDetailFromChart(loadedChart, chartVersionToInfo(chartVersion, repoName)), nil
}

func chartDetailFromChart(chart *chart.Chart, info ChartInfo) *ChartDetail {
	detail := &ChartDetail{ChartInfo: info}

	// Extract README
	for _, f := range chart.Files {
		name := strings.ToLower(f.Name)
		if name == "readme.md" || name == "readme.txt" || name == "readme" {
			detail.Readme = string(f.Data)
			break
		}
	}

	// Get default values
	if chart.Values != nil {
		detail.Values = chart.Values
	}

	// Get values schema if present
	if chart.Schema != nil {
		detail.ValuesSchema = string(chart.Schema)
	}

	// Get maintainers
	if chart.Metadata.Maintainers != nil {
		for _, m := range chart.Metadata.Maintainers {
			detail.Maintainers = append(detail.Maintainers, Maintainer{
				Name:  m.Name,
				Email: m.Email,
				URL:   m.URL,
			})
		}
	}

	// Get sources and keywords
	detail.Sources = chart.Metadata.Sources
	detail.Keywords = chart.Metadata.Keywords

	return detail
}

// Install installs a new Helm release
func (c *Client) Install(req *InstallRequest) (*HelmRelease, error) {
	actionConfig, err := c.getActionConfig(req.Namespace)
	if err != nil {
		return nil, err
	}
	return c.installWith(actionConfig, req)
}

func (c *Client) installWith(actionConfig *action.Configuration, req *InstallRequest) (*HelmRelease, error) {
	var chartURL string
	var indexDigest string
	var downloadEntry *repo.Entry
	resolvedVersion := req.Version

	// Check if the repository is a URL (for ArtifactHub installs) or a local repo name
	isRepoURL := strings.HasPrefix(req.Repository, "http://") || strings.HasPrefix(req.Repository, "https://")
	isOCI := registry.IsOCI(req.Repository)

	if isOCI {
		var err error
		chartURL, err = resolveOCIChartURL(req.Repository, req.ChartName)
		if err != nil {
			return nil, err
		}
	} else if isRepoURL {
		downloadEntry = &repo.Entry{URL: req.Repository}
		// Direct URL - fetch the repository index to find the chart
		repoURL := strings.TrimSuffix(req.Repository, "/")

		// Try to fetch the index.yaml from the repo to find the chart URL
		indexURL := repoURL + "/index.yaml"
		resp, err := httpClient.Get(indexURL)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch repository index: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("repository %s returned status %d", req.Repository, resp.StatusCode)
		}

		// Save to temp file and load (repo package doesn't have LoadIndexFromBytes)
		tmpFile, err := os.CreateTemp("", "helm-index-*.yaml")
		if err != nil {
			return nil, fmt.Errorf("failed to create temp file: %w", err)
		}
		defer os.Remove(tmpFile.Name())
		defer tmpFile.Close()

		indexBytes := new(bytes.Buffer)
		indexBytes.ReadFrom(resp.Body)
		if _, err := tmpFile.Write(indexBytes.Bytes()); err != nil {
			return nil, fmt.Errorf("failed to write temp index: %w", err)
		}
		tmpFile.Close()

		indexFile, err := repo.LoadIndexFile(tmpFile.Name())
		if err != nil {
			return nil, fmt.Errorf("failed to parse repository index: %w", err)
		}

		// Find the chart version
		versions, ok := indexFile.Entries[req.ChartName]
		if !ok || len(versions) == 0 {
			return nil, fmt.Errorf("chart %s not found in repository", req.ChartName)
		}

		var chartVersion *repo.ChartVersion
		if req.Version == "" || req.Version == "latest" {
			chartVersion = versions[0]
		} else {
			for _, v := range versions {
				if v.Version == req.Version {
					chartVersion = v
					break
				}
			}
		}

		if chartVersion == nil {
			return nil, fmt.Errorf("version %s not found for chart %s", req.Version, req.ChartName)
		}
		resolvedVersion = chartVersion.Version
		indexDigest = chartVersion.Digest

		// Build chart URL
		chartURL = chartVersion.URLs[0]
		if !isAbsoluteChartURL(chartURL) {
			chartURL = repoURL + "/" + chartURL
		}
	} else {
		// Local repository name - use existing logic
		repoFile := c.settings.RepositoryConfig
		f, err := repo.LoadFile(repoFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load repo file: %w", err)
		}

		// Find repository
		var repoEntry *repo.Entry
		for _, r := range f.Repositories {
			if r.Name == req.Repository {
				repoEntry = r
				break
			}
		}

		downloadEntry = repoEntry
		if repoEntry == nil {
			return nil, fmt.Errorf("repository %s not found", req.Repository)
		}

		// Load index and find chart
		cacheDir := c.settings.RepositoryCache
		indexPath := filepath.Join(cacheDir, req.Repository+"-index.yaml")
		indexFile, err := repo.LoadIndexFile(indexPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load index file: %w", err)
		}

		versions, ok := indexFile.Entries[req.ChartName]
		if !ok || len(versions) == 0 {
			return nil, fmt.Errorf("chart %s not found", req.ChartName)
		}

		var chartVersion *repo.ChartVersion
		if req.Version == "" || req.Version == "latest" {
			chartVersion = versions[0]
		} else {
			for _, v := range versions {
				if v.Version == req.Version {
					chartVersion = v
					break
				}
			}
		}

		if chartVersion == nil {
			return nil, fmt.Errorf("version %s not found for chart %s", req.Version, req.ChartName)
		}
		resolvedVersion = chartVersion.Version
		indexDigest = chartVersion.Digest

		// Build chart URL
		chartURL = chartVersion.URLs[0]
		if !isAbsoluteChartURL(chartURL) {
			chartURL = strings.TrimSuffix(repoEntry.URL, "/") + "/" + chartURL
		}
	}

	mode, err := preInstallCheck(actionConfig, req.ReleaseName, req.Namespace)
	if err != nil {
		return nil, err
	}
	resolvedSource, err := c.installChartSource(req)
	if err != nil {
		return nil, fmt.Errorf("failed to record chart source: %w", err)
	}
	if resolvedSource != nil {
		if err := validateChartSourceCandidate(resolvedSource); err != nil {
			return nil, err
		}
	}
	req.resolvedSource = resolvedSource

	var loadedChart *chart.Chart
	if registry.IsOCI(chartURL) {
		cp, locateErr := c.locateChartPath(actionConfig, chartURL, resolvedVersion)
		if locateErr != nil {
			return nil, fmt.Errorf("failed to locate chart: %w", locateErr)
		}
		loadedChart, err = loadChartWithDigest(cp, indexDigest)
	} else {
		body, fetchErr := c.getRepositoryChart(downloadEntry, chartURL)
		if fetchErr != nil {
			return nil, fmt.Errorf("failed to download chart: %w", fetchErr)
		}
		if err := verifyChartDigest(body.Bytes(), indexDigest); err != nil {
			return nil, fmt.Errorf("chart %s version %s: %w", req.ChartName, resolvedVersion, withChartDigestGuidance(err, isRepoURL))
		}
		loadedChart, err = loader.LoadArchive(body)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load chart %s version %s: %w", req.ChartName, resolvedVersion, withChartDigestGuidance(err, isRepoURL))
	}

	if mode != installFresh {
		log.Printf("[helm] install %q/%q: prior release record exists, recovering via %s", req.Namespace, req.ReleaseName, recoveryMode(mode))
	}
	rel, err := runInstallOrUpgrade(actionConfig, req, loadedChart, mode)
	if err != nil {
		return nil, fmt.Errorf("install failed: %w", err)
	}

	return installedHelmRelease(rel), nil
}

func (c *Client) installWithProgressUsing(actionConfig *action.Configuration, req *InstallRequest, progressCh chan<- InstallProgress) (*HelmRelease, error) {
	sendProgress := func(phase, message, detail string) {
		select {
		case progressCh <- InstallProgress{Phase: phase, Message: message, Detail: detail}:
		default:
			// Channel full or closed, skip
		}
	}

	var chartURL string
	var indexDigest string
	var downloadEntry *repo.Entry
	resolvedVersion := req.Version

	// Check if the repository is a URL (for ArtifactHub installs) or a local repo name
	isRepoURL := strings.HasPrefix(req.Repository, "http://") || strings.HasPrefix(req.Repository, "https://")
	isOCI := registry.IsOCI(req.Repository)

	if isOCI {
		var err error
		chartURL, err = resolveOCIChartURL(req.Repository, req.ChartName)
		if err != nil {
			return nil, err
		}
		sendProgress("resolving", "Resolving chart from OCI registry...", chartURL)
	} else if isRepoURL {
		downloadEntry = &repo.Entry{URL: req.Repository}
		sendProgress("fetching", "Fetching repository index...", req.Repository)

		repoURL := strings.TrimSuffix(req.Repository, "/")
		indexURL := repoURL + "/index.yaml"
		resp, err := httpClient.Get(indexURL)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch repository index: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("repository %s returned status %d", req.Repository, resp.StatusCode)
		}

		sendProgress("parsing", "Parsing repository index...", "")

		tmpFile, err := os.CreateTemp("", "helm-index-*.yaml")
		if err != nil {
			return nil, fmt.Errorf("failed to create temp file: %w", err)
		}
		defer os.Remove(tmpFile.Name())
		defer tmpFile.Close()

		indexBytes := new(bytes.Buffer)
		indexBytes.ReadFrom(resp.Body)
		if _, err := tmpFile.Write(indexBytes.Bytes()); err != nil {
			return nil, fmt.Errorf("failed to write temp index: %w", err)
		}
		tmpFile.Close()

		indexFile, err := repo.LoadIndexFile(tmpFile.Name())
		if err != nil {
			return nil, fmt.Errorf("failed to parse repository index: %w", err)
		}

		versions, ok := indexFile.Entries[req.ChartName]
		if !ok || len(versions) == 0 {
			return nil, fmt.Errorf("chart %s not found in repository", req.ChartName)
		}

		var chartVersion *repo.ChartVersion
		if req.Version == "" || req.Version == "latest" {
			chartVersion = versions[0]
		} else {
			for _, v := range versions {
				if v.Version == req.Version {
					chartVersion = v
					break
				}
			}
		}

		if chartVersion == nil {
			return nil, fmt.Errorf("version %s not found for chart %s", req.Version, req.ChartName)
		}
		resolvedVersion = chartVersion.Version
		indexDigest = chartVersion.Digest

		chartURL = chartVersion.URLs[0]
		if !isAbsoluteChartURL(chartURL) {
			chartURL = repoURL + "/" + chartURL
		}
	} else {
		sendProgress("resolving", "Resolving chart from local repository...", req.Repository)

		repoFile := c.settings.RepositoryConfig
		f, err := repo.LoadFile(repoFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load repo file: %w", err)
		}

		var repoEntry *repo.Entry
		for _, r := range f.Repositories {
			if r.Name == req.Repository {
				repoEntry = r
				break
			}
		}

		downloadEntry = repoEntry
		if repoEntry == nil {
			return nil, fmt.Errorf("repository %s not found", req.Repository)
		}

		cacheDir := c.settings.RepositoryCache
		indexPath := filepath.Join(cacheDir, req.Repository+"-index.yaml")
		indexFile, err := repo.LoadIndexFile(indexPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load index file: %w", err)
		}

		versions, ok := indexFile.Entries[req.ChartName]
		if !ok || len(versions) == 0 {
			return nil, fmt.Errorf("chart %s not found", req.ChartName)
		}

		var chartVersion *repo.ChartVersion
		if req.Version == "" || req.Version == "latest" {
			chartVersion = versions[0]
		} else {
			for _, v := range versions {
				if v.Version == req.Version {
					chartVersion = v
					break
				}
			}
		}

		if chartVersion == nil {
			return nil, fmt.Errorf("version %s not found for chart %s", req.Version, req.ChartName)
		}
		resolvedVersion = chartVersion.Version
		indexDigest = chartVersion.Digest

		chartURL = chartVersion.URLs[0]
		if !isAbsoluteChartURL(chartURL) {
			chartURL = strings.TrimSuffix(repoEntry.URL, "/") + "/" + chartURL
		}
	}

	// Pre-flight before downloading: a deployed/pending release is knowable
	// from local Helm storage and we shouldn't waste bandwidth + show
	// "Downloading..." progress to a user who'll get a 409 anyway.
	mode, err := preInstallCheck(actionConfig, req.ReleaseName, req.Namespace)
	if err != nil {
		return nil, err
	}
	resolvedSource, err := c.installChartSource(req)
	if err != nil {
		return nil, fmt.Errorf("failed to record chart source: %w", err)
	}
	if resolvedSource != nil {
		if err := validateChartSourceCandidate(resolvedSource); err != nil {
			return nil, err
		}
	}
	req.resolvedSource = resolvedSource

	sendProgress("downloading", fmt.Sprintf("Downloading chart %s-%s...", req.ChartName, req.Version), chartURL)

	var loadedChart *chart.Chart
	if registry.IsOCI(chartURL) {
		chartPath, err := c.locateChartPath(actionConfig, chartURL, resolvedVersion)
		if err != nil {
			return nil, fmt.Errorf("failed to locate chart: %w", err)
		}
		sendProgress("loading", "Loading chart...", chartPath)
		loadedChart, err = loadChartWithDigest(chartPath, indexDigest)
		if err != nil {
			return nil, fmt.Errorf("failed to load chart %s version %s: %w", req.ChartName, resolvedVersion, withChartDigestGuidance(err, isRepoURL))
		}
	} else {
		body, fetchErr := c.getRepositoryChart(downloadEntry, chartURL)
		if fetchErr != nil {
			return nil, fmt.Errorf("failed to download chart: %w", fetchErr)
		}
		sendProgress("loading", "Loading chart...", "")
		if err := verifyChartDigest(body.Bytes(), indexDigest); err != nil {
			return nil, fmt.Errorf("chart %s version %s: %w", req.ChartName, resolvedVersion, withChartDigestGuidance(err, isRepoURL))
		}
		loadedChart, err = loader.LoadArchive(body)
		if err != nil {
			return nil, fmt.Errorf("failed to load chart %s version %s: %w", req.ChartName, resolvedVersion, withChartDigestGuidance(err, isRepoURL))
		}

	}

	switch mode {
	case installFresh:
		sendProgress("installing", fmt.Sprintf("Installing %s to namespace %s...", req.ReleaseName, req.Namespace), "")
		if createsNamespace(req) {
			sendProgress("installing", fmt.Sprintf("Creating namespace %s if needed...", req.Namespace), "")
		}
	case installReplace:
		sendProgress("installing", fmt.Sprintf("Replacing prior uninstalled release %s in %s...", req.ReleaseName, req.Namespace), "")
	case installUpgrade:
		sendProgress("installing", fmt.Sprintf("Recovering prior failed release %s in %s...", req.ReleaseName, req.Namespace), "")
	}

	rel, err := runInstallOrUpgrade(actionConfig, req, loadedChart, mode)
	if err != nil {
		return nil, fmt.Errorf("install failed: %w", err)
	}

	sendProgress("complete", fmt.Sprintf("Successfully installed %s", req.ReleaseName), "")

	return installedHelmRelease(rel), nil
}

// installedHelmRelease converts the immediate result of an install action.
// Unlike toHelmRelease (the list/detail path), it deliberately does not query
// Radar's informer cache for post-install resource health.
func installedHelmRelease(rel *release.Release) *HelmRelease {
	return &HelmRelease{
		Name: rel.Name, Namespace: rel.Namespace,
		Chart: rel.Chart.Metadata.Name, ChartVersion: rel.Chart.Metadata.Version,
		AppVersion: rel.Chart.Metadata.AppVersion, Status: rel.Info.Status.String(),
		Revision: rel.Version, Updated: rel.Info.LastDeployed.Time,
	}
}

// Helper function to convert chart version to ChartInfo
func chartVersionToInfo(v *repo.ChartVersion, repoName string) ChartInfo {
	return ChartInfo{
		Name:        v.Name,
		Version:     v.Version,
		AppVersion:  v.AppVersion,
		Description: v.Description,
		Icon:        v.Icon,
		Repository:  repoName,
		Home:        v.Home,
		Deprecated:  v.Deprecated,
	}
}

// ============================================================================
// ArtifactHub Integration
// ============================================================================

const artifactHubBaseURL = "https://artifacthub.io/api/v1"

// SearchArtifactHub searches for charts on ArtifactHub
// sort can be: "relevance" (default), "stars", or "last_updated"
func SearchArtifactHub(query string, offset, limit int, official, verified bool, sort string) (*ArtifactHubSearchResult, error) {
	// Build query URL (escape user input to prevent query string injection)
	searchURL := fmt.Sprintf("%s/packages/search?kind=0&ts_query_web=%s&offset=%d&limit=%d",
		artifactHubBaseURL, url.QueryEscape(query), offset, limit)

	// Add sort parameter (ArtifactHub uses "sort" query param)
	if sort != "" && sort != "relevance" {
		searchURL += "&sort=" + url.QueryEscape(sort)
	}

	// Add filters
	if official {
		searchURL += "&official=true"
	}
	if verified {
		searchURL += "&verified_publisher=true"
	}

	// Make HTTP request
	resp, err := httpClient.Get(searchURL)
	if err != nil {
		return nil, fmt.Errorf("failed to search ArtifactHub: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ArtifactHub returned status %d", resp.StatusCode)
	}

	// Parse response
	var apiResp artifactHubSearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to parse ArtifactHub response: %w", err)
	}

	// Convert to our types
	result := &ArtifactHubSearchResult{
		Charts: make([]ArtifactHubChart, 0, len(apiResp.Packages)),
		Total:  len(apiResp.Packages),
	}

	for _, pkg := range apiResp.Packages {
		chart := convertArtifactHubPackage(pkg)
		result.Charts = append(result.Charts, chart)
	}

	return result, nil
}

// GetArtifactHubChart gets detailed chart info from ArtifactHub
func GetArtifactHubChart(repoName, chartName, version string) (*ArtifactHubChartDetail, error) {
	url := fmt.Sprintf("%s/packages/helm/%s/%s", artifactHubBaseURL, repoName, chartName)
	if version != "" && version != "latest" {
		url += "/" + version
	}

	resp, err := httpClient.Get(url)
	if err != nil {
		return nil, fmt.Errorf("failed to get chart from ArtifactHub: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("chart %s/%s not found on ArtifactHub", repoName, chartName)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("ArtifactHub returned status %d", resp.StatusCode)
	}

	var apiResp artifactHubPackageDetail
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to parse ArtifactHub response: %w", err)
	}

	detail := convertArtifactHubDetail(apiResp)

	// If values not included in main response, fetch separately using package ID
	if detail.Values == "" && detail.PackageID != "" {
		chartVersion := version
		if chartVersion == "" || chartVersion == "latest" {
			chartVersion = detail.Version
		}
		if values, err := GetArtifactHubValuesByPackageID(detail.PackageID, chartVersion); err == nil && values != "" {
			detail.Values = values
		}
	}

	return detail, nil
}

// GetArtifactHubReadme gets the README for a chart
func GetArtifactHubReadme(repoName, chartName, version string) (string, error) {
	url := fmt.Sprintf("%s/packages/helm/%s/%s/%s/readme", artifactHubBaseURL, repoName, chartName, version)

	resp, err := httpClient.Get(url)
	if err != nil {
		return "", fmt.Errorf("failed to get README: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", nil // README not available
	}

	body := new(bytes.Buffer)
	body.ReadFrom(resp.Body)
	return body.String(), nil
}

// GetArtifactHubValuesByPackageID gets the default values for a chart using its package ID
func GetArtifactHubValuesByPackageID(packageID, version string) (string, error) {
	// ArtifactHub uses package ID in the values URL: /api/v1/packages/{packageId}/{version}/values
	url := fmt.Sprintf("%s/packages/%s/%s/values", artifactHubBaseURL, packageID, version)

	resp, err := httpClient.Get(url)
	if err != nil {
		return "", fmt.Errorf("failed to get values: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return "", nil // Values not available
	}

	// Check content type - should be text/plain or application/x-yaml, not text/html
	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "text/html") {
		return "", nil // Got HTML instead of YAML, values not available
	}

	body := new(bytes.Buffer)
	body.ReadFrom(resp.Body)
	content := body.String()

	// Double-check: if content looks like HTML, reject it
	if strings.HasPrefix(strings.TrimSpace(content), "<!DOCTYPE") || strings.HasPrefix(strings.TrimSpace(content), "<html") {
		return "", nil
	}

	return content, nil
}

// Internal types for ArtifactHub API responses

type artifactHubSearchResponse struct {
	Packages []artifactHubPackage `json:"packages"`
}

type artifactHubPackage struct {
	PackageID             string                     `json:"package_id"`
	Name                  string                     `json:"name"`
	NormalizedName        string                     `json:"normalized_name"`
	LogoImageID           string                     `json:"logo_image_id,omitempty"`
	Stars                 int                        `json:"stars"`
	Description           string                     `json:"description,omitempty"`
	Version               string                     `json:"version"`
	AppVersion            string                     `json:"app_version,omitempty"`
	Deprecated            bool                       `json:"deprecated"`
	Official              bool                       `json:"official"`
	Signed                bool                       `json:"signed"`
	HasValuesSchema       bool                       `json:"has_values_schema"`
	SecurityReportSummary *artifactHubSecurityReport `json:"security_report_summary,omitempty"`
	ProductionOrgsCount   int                        `json:"production_organizations_count"`
	TS                    int64                      `json:"ts"` // Unix timestamp
	Repository            artifactHubRepo            `json:"repository"`
	License               string                     `json:"license,omitempty"`
}

type artifactHubRepo struct {
	Name                    string `json:"name"`
	URL                     string `json:"url"`
	Official                bool   `json:"official"`
	VerifiedPublisher       bool   `json:"verified_publisher"`
	OrganizationName        string `json:"organization_name,omitempty"`
	OrganizationDisplayName string `json:"organization_display_name,omitempty"`
	UserAlias               string `json:"user_alias,omitempty"`
	DisplayName             string `json:"display_name,omitempty"`
}

type artifactHubSecurityReport struct {
	Critical int `json:"critical,omitempty"`
	High     int `json:"high,omitempty"`
	Medium   int `json:"medium,omitempty"`
	Low      int `json:"low,omitempty"`
	Unknown  int `json:"unknown,omitempty"`
}

type artifactHubPackageDetail struct {
	artifactHubPackage
	Readme            string                  `json:"readme,omitempty"`
	DefaultValues     string                  `json:"default_values,omitempty"`
	ValuesSchema      map[string]any          `json:"values_schema,omitempty"`
	HomeURL           string                  `json:"home_url,omitempty"`
	Maintainers       []artifactHubMaintainer `json:"maintainers,omitempty"`
	Links             []artifactHubLink       `json:"links,omitempty"`
	AvailableVersions []artifactHubVersion    `json:"available_versions,omitempty"`
	Install           string                  `json:"install,omitempty"`
	Keywords          []string                `json:"keywords,omitempty"`
}

type artifactHubMaintainer struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

type artifactHubLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type artifactHubVersion struct {
	Version string `json:"version"`
	TS      int64  `json:"ts"`
}

// Converters

func convertArtifactHubPackage(pkg artifactHubPackage) ArtifactHubChart {
	chart := ArtifactHubChart{
		PackageID:   pkg.PackageID,
		Name:        pkg.Name,
		Version:     pkg.Version,
		AppVersion:  pkg.AppVersion,
		Description: pkg.Description,
		Deprecated:  pkg.Deprecated,
		Official:    pkg.Official,
		Stars:       pkg.Stars,
		License:     pkg.License,
		UpdatedAt:   pkg.TS,
		Signed:      pkg.Signed,
		HasSchema:   pkg.HasValuesSchema,
		OrgCount:    pkg.ProductionOrgsCount,
		Repository: ArtifactHubRepository{
			Name:                    pkg.Repository.Name,
			URL:                     pkg.Repository.URL,
			Official:                pkg.Repository.Official,
			VerifiedPublisher:       pkg.Repository.VerifiedPublisher,
			OrganizationName:        pkg.Repository.OrganizationName,
			OrganizationDisplayName: pkg.Repository.OrganizationDisplayName,
			UserAlias:               pkg.Repository.UserAlias,
			DisplayName:             pkg.Repository.DisplayName,
		},
	}

	// Build logo URL if available
	if pkg.LogoImageID != "" {
		chart.LogoURL = fmt.Sprintf("https://artifacthub.io/image/%s", pkg.LogoImageID)
	}

	// Convert security info
	if pkg.SecurityReportSummary != nil {
		chart.Security = &ArtifactHubSecurity{
			Critical: pkg.SecurityReportSummary.Critical,
			High:     pkg.SecurityReportSummary.High,
			Medium:   pkg.SecurityReportSummary.Medium,
			Low:      pkg.SecurityReportSummary.Low,
			Unknown:  pkg.SecurityReportSummary.Unknown,
		}
	}

	return chart
}

func convertArtifactHubDetail(pkg artifactHubPackageDetail) *ArtifactHubChartDetail {
	detail := &ArtifactHubChartDetail{
		ArtifactHubChart: convertArtifactHubPackage(pkg.artifactHubPackage),
		Readme:           pkg.Readme,
		Values:           pkg.DefaultValues,
		Install:          pkg.Install,
	}

	detail.HomeURL = pkg.HomeURL
	detail.Keywords = pkg.Keywords

	// Convert values schema to string if present
	if pkg.ValuesSchema != nil {
		if schemaBytes, err := json.Marshal(pkg.ValuesSchema); err == nil {
			detail.ValuesSchema = string(schemaBytes)
		}
	}

	// Convert maintainers
	for _, m := range pkg.Maintainers {
		detail.Maintainers = append(detail.Maintainers, ArtifactHubMaintainer{
			Name:  m.Name,
			Email: m.Email,
		})
	}

	// Convert links
	for _, l := range pkg.Links {
		detail.Links = append(detail.Links, ArtifactHubLink{
			Name: l.Name,
			URL:  l.URL,
		})
	}

	// Convert available versions
	for _, v := range pkg.AvailableVersions {
		detail.Versions = append(detail.Versions, ArtifactHubVersionSummary{
			Version:   v.Version,
			CreatedAt: v.TS,
		})
	}

	return detail
}
