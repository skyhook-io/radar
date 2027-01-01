package helm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/redaction"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
	"helm.sh/helm/v3/pkg/storage/driver"
)

// IsForbiddenError checks if an error is a Kubernetes RBAC forbidden error
func IsForbiddenError(err error) bool {
	if err == nil {
		return false
	}
	errLower := strings.ToLower(err.Error())
	return strings.Contains(errLower, "forbidden") || strings.Contains(errLower, "unauthorized")
}

// writeReleaseReadError reports a failed read of release content made as the
// caller. Helm stores releases as Secrets, so a denial is the caller's
// Kubernetes RBAC, not a server fault.
func writeReleaseReadError(w http.ResponseWriter, err error) {
	if msg, ok := k8s.BlockedRefusalIn(err.Error()); ok {
		writeError(w, http.StatusForbidden, msg)
		return
	}
	if sourceErrorCode(err) != "" {
		writeChartSourceOperationError(w, err, "read-release", "", "")
		return
	}
	if isReleaseReadForbidden(err) {
		writeError(w, http.StatusForbidden, "insufficient permissions to read this Helm release: "+err.Error())
		return
	}
	log.Printf("[helm] Failed to read release content: %v", err)
	writeError(w, http.StatusInternalServerError, err.Error())
}

// isReleaseReadForbidden matches a Kubernetes denial only. Preview can fetch a
// chart, and a repository's own 401/403 is not the caller's RBAC. The text
// match covers Helm paths that flatten the API error; "is forbidden: User" is
// the apiserver's RBAC denial wording.
func isReleaseReadForbidden(err error) bool {
	return apierrors.IsForbidden(err) || strings.Contains(err.Error(), "is forbidden: User")
}

// userCreds pulls the auth user off the request for *AsUser helpers.
// Returns nil when no user is attached (auth disabled / local binary),
// which the *AsUser methods treat as "use the SA identity".
func userCreds(r *http.Request) *pkgauth.User {
	return auth.UserFromContext(r.Context())
}

// decodeApplyValuesRequest parses an apply-values body. Apply always targets
// the release's current chart; changing the chart version goes through the
// upgrade endpoints. Preview shares the request type and accepts
// Version/Repository, so a chart-change request here fails loudly instead of
// applying against the current chart while the caller believes the version
// changed.
func decodeApplyValuesRequest(body io.Reader) (ApplyValuesRequest, error) {
	var req ApplyValuesRequest
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		return req, fmt.Errorf("invalid request body: %s", err.Error())
	}
	if req.Version != "" || req.Repository != "" || req.SourceUpgrade != nil {
		return req, errors.New("version and repository are not supported when applying values; use the upgrade endpoint to change the chart version")
	}
	return req, nil
}

func decodeOptionalApplyValuesRequest(body io.Reader) (map[string]any, error) {
	if body == nil {
		return nil, nil
	}
	var req ApplyValuesRequest
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		if err == io.EOF {
			return nil, nil
		}
		return nil, err
	}
	return req.Values, nil
}

// Handlers provides HTTP handlers for Helm endpoints
type Handlers struct {
	ConfigWriteAllowed func(http.ResponseWriter, *http.Request) bool
	// resolveNamespaces maps a request to the namespaces a Helm list should
	// query. It returns (nil, true) for cluster-wide access, (namespaces, true)
	// to list those namespaces and merge, and (_, false) when the identity has
	// no namespace access. Injected by the server so the helm package doesn't
	// depend on its per-user RBAC plumbing. May be nil in tests that don't
	// exercise the list endpoints.
	resolveNamespaces func(r *http.Request) ([]string, bool)
	// ObjectScope builds the caller's view of cached objects, for reads that
	// don't touch Helm's storage and for the live status release health is
	// computed from. Nil, or a nil result, means the cache isn't available.
	// Injected for the same reason as resolveNamespaces.
	ObjectScope func(r *http.Request) *ObjectScope
	// ResolveStorageNamespaces is resolveNamespaces that also reports whether
	// every Secrets check behind it was answered, and the namespaces it left
	// out because the identity can't list Secrets there. The inventory treats
	// a namespace missing from the result as denied, so it needs to know. Nil
	// falls back to resolveNamespaces with every check answered.
	ResolveStorageNamespaces func(r *http.Request) (namespaces []string, ok bool, checked bool, skipped []string)
	// BindWrite wraps the routes that change the cluster, so they run only on
	// the connection the caller names. Injected by the server; nil leaves
	// them unwrapped.
	BindWrite func(http.HandlerFunc) http.HandlerFunc
	// BindAction pairs an installed Helm operation with Radar's action registry.
	BindAction func(string, http.Handler) http.Handler
	// AdmitWrite is BindWrite's check for a handler that learns from the body
	// whether it writes to the cluster. It answers the refusal itself.
	AdmitWrite func(http.ResponseWriter, *http.Request) (k8s.Admission, bool)
}

// The permission preflight reads capabilities from the serving cluster. Its
// result can authorize a chart download only if it checked the admitted one.
func stillAdmitted(w http.ResponseWriter, r *http.Request) bool {
	if k8s.StillBound(r.Context()) {
		return true
	}
	writeErrorPayload(w, http.StatusConflict, map[string]string{
		"error":      "Nothing was changed: the cluster changed while this request was being prepared. Check the current cluster and try again.",
		"error_code": "context_changed",
	})
	return false
}

func (h *Handlers) bind(next http.HandlerFunc) http.HandlerFunc {
	if h.BindWrite == nil {
		return next
	}
	return h.BindWrite(next)
}

// ReleaseReadDeniedCode tags a 403 that is Kubernetes refusing the caller's own
// read of Helm's storage, not any other refusal on the same route.
const ReleaseReadDeniedCode = "release_read_denied"

// NewHandlers creates a new Handlers instance. resolveNamespaces lets the list
// endpoints degrade gracefully for namespace-restricted identities (see
// handleListReleases); pass nil only in tests that don't hit those routes.
func NewHandlers(resolveNamespaces func(r *http.Request) ([]string, bool)) *Handlers {
	return &Handlers{resolveNamespaces: resolveNamespaces}
}

// listNamespaces resolves which namespaces a Helm list should query. Falls back
// to cluster-wide (nil, true) when no resolver is wired.
func (h *Handlers) listNamespaces(r *http.Request) ([]string, bool) {
	if h.resolveNamespaces == nil {
		return nil, true
	}
	return h.resolveNamespaces(r)
}

func (h *Handlers) storageNamespaces(r *http.Request) ([]string, bool, bool, []string) {
	if h.ResolveStorageNamespaces != nil {
		return h.ResolveStorageNamespaces(r)
	}
	namespaces, ok := h.listNamespaces(r)
	return namespaces, ok, true, nil
}

func (h *Handlers) registerAction(r chi.Router, method, pattern, verb string, handler http.HandlerFunc) {
	var wrapped http.Handler = h.bind(handler)
	if h.BindAction != nil {
		wrapped = h.BindAction(verb, wrapped)
	}
	r.Method(method, pattern, wrapped)
}

// RegisterRoutes registers Helm routes on the given router
func (h *Handlers) RegisterRoutes(r chi.Router) {
	r.Route("/helm", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(k8s.CaptureConnection(r.Context())))
			})
		})
		// Release management
		r.Get("/releases", h.handleListReleases)
		r.Get("/inventory", h.handleInventory)
		r.Get("/inventory/{namespace}/{name}", h.handleObservedRelease)
		h.registerAction(r, http.MethodPost, "/releases", "install", h.handleInstall)
		h.registerAction(r, http.MethodPost, "/releases/install-stream", "install", h.handleInstallStream)
		r.Get("/releases/{namespace}/{name}", h.handleGetRelease)
		r.Get("/releases/{namespace}/{name}/manifest", h.handleGetManifest)
		r.Get("/releases/{namespace}/{name}/values/diff", h.handleGetValuesDiff)
		r.Get("/releases/{namespace}/{name}/values", h.handleGetValues)
		r.Get("/releases/{namespace}/{name}/diff", h.handleGetDiff)
		r.Get("/releases/{namespace}/{name}/notes/diff", h.handleGetNotesDiff)
		r.Get("/releases/{namespace}/{name}/hooks/diff", h.handleGetHooksDiff)
		r.Get("/releases/{namespace}/{name}/resources/diff", h.handleGetResourceDiff)
		r.Get("/releases/{namespace}/{name}/upgrade-info", h.handleCheckUpgrade)
		r.Get("/releases/{namespace}/{name}/versions", h.handleAvailableVersions)
		r.Get("/releases/{namespace}/{name}/source", h.handleSourceStatus)
		r.Get("/releases/{namespace}/{name}/source/versions", h.handleSourceVersions)
		r.Get("/upgrade-check", h.handleBatchUpgradeCheck)
		// Actions (write operations, with streaming and source-upgrade transport aliases)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/rollback", "rollback", h.handleRollback)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/rollback-stream", "rollback", h.handleRollbackStream)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/upgrade", "upgrade", h.handleUpgrade)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/upgrade-stream", "upgrade", h.handleUpgradeStream)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/source/upgrade", "upgrade", h.handleUpgrade)
		h.registerAction(r, http.MethodPost, "/releases/{namespace}/{name}/source/upgrade-stream", "upgrade", h.handleUpgradeStream)
		r.Post("/releases/{namespace}/{name}/source/preview", h.handlePreviewValues)
		r.Post("/releases/{namespace}/{name}/values/preview", h.handlePreviewValues)
		h.registerAction(r, http.MethodPut, "/releases/{namespace}/{name}/values", "apply-values", h.handleApplyValues)
		h.registerAction(r, http.MethodPut, "/releases/{namespace}/{name}/source", "set-source", h.handleSetSource)
		h.registerAction(r, http.MethodDelete, "/releases/{namespace}/{name}", "uninstall", h.handleUninstall)

		// Chart browser (local repositories)
		r.Get("/repositories", h.handleListRepositories)
		r.Post("/repositories", h.handleAddRepository)
		r.Post("/repositories/{name}/update", h.handleUpdateRepository)

		// Registered OCI chart sources (the OCI analog of `helm repo add`) — let
		// Radar track upgrades for the user's own OCI-published charts.
		r.Get("/oci-sources", h.handleListOCISources)
		r.Post("/oci-sources", h.handleAddOCISource)
		r.Delete("/oci-sources", h.handleRemoveOCISource)
		r.Get("/charts", h.handleSearchCharts)
		r.Get("/charts/{repo}/{chart}", h.handleGetChartDetail)
		r.Get("/charts/{repo}/{chart}/{version}", h.handleGetChartDetailVersion)

		// ArtifactHub integration
		r.Get("/artifacthub/search", h.handleArtifactHubSearch)
		r.Get("/artifacthub/charts/{repo}/{chart}", h.handleArtifactHubChart)
		r.Get("/artifacthub/charts/{repo}/{chart}/{version}", h.handleArtifactHubChartVersion)
	})
}

func (h *Handlers) handleSourceStatus(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	var status *ChartSourceStatus
	var err error
	if user := auth.UserFromContext(r.Context()); user != nil {
		status, err = client.SourceStatusAsUser(r.Context(), namespace, name, user)
	} else {
		status, err = client.SourceStatus(namespace, name)
	}
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}
	writeJSON(w, status)
}

func (h *Handlers) handleSetSource(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}
	var req SetChartSourceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	namespace, name := chi.URLParam(r, "namespace"), chi.URLParam(r, "name")
	selected := ChartSourceCandidate{Type: req.Type, Reference: req.Reference, URL: req.URL}
	if err := client.setSourceForWrite(r.Context(), namespace, name, selected); err != nil {
		writeChartSourceOperationError(w, err, "associate-source", namespace, name)
		return
	}
	writeJSON(w, map[string]string{"status": "success"})
}

// handleListReleases returns all Helm releases
func (h *Handlers) handleListReleases(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	// The scope comes first, as in handleInventory: its namespace check caches
	// the caller's answer for the resolver.
	scope := h.objectScope(r)
	// Resolve which namespaces to list. An explicit ?namespace= is honored by
	// the resolver (via the request query); when none is given, a
	// namespace-restricted identity resolves to its accessible namespaces
	// instead of a cluster-wide `list secrets` that would 403.
	namespaces, ok := h.listNamespaces(r)
	if !ok {
		writeJSON(w, []HelmRelease{})
		return
	}

	user := userCreds(r)
	releases, err := client.ListReleasesAcrossNamespaces(r.Context(), namespaces, user, scope)
	if err != nil {
		if errors.Is(r.Context().Err(), context.Canceled) {
			return // the caller left; this is not a Helm failure
		}
		if msg, protected := k8s.BlockedRefusalIn(err.Error()); protected {
			writeError(w, http.StatusForbidden, msg)
			return
		}
		if ReleaseReadDeniedForCaller(err) {
			writeError(w, http.StatusForbidden, "insufficient permissions to list Helm releases")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, releases)
}

// handleInventory returns the Helm list as far as the caller's access reaches.
// Helm's storage is read as the caller, and that is the only Secret read here.
// Where it is denied, rows come from the stamps on objects the caller can
// already read, through the same per-user gates as search, so nothing in them
// exceeds the caller's access. Without authentication the caller is Radar's
// own identity, and the route shows no more than /api/resources does.
func (h *Handlers) handleInventory(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	// The scope comes first: its namespace check caches the caller's answer, so
	// the resolver can't get a different one and pass off a failed check as no
	// access.
	scope := h.objectScope(r)
	namespaces, ok, checked, skipped := h.storageNamespaces(r)
	if !ok {
		namespaces = []string{}
	}
	inventory, err := client.ReadInventory(r.Context(), InventoryRequest{StorageNamespaces: namespaces, StorageSkipped: skipped, StorageCheckFailed: !checked, User: userCreds(r), Scope: scope})
	if err != nil {
		writeInventoryError(w, r, err)
		return
	}
	writeJSON(w, inventory)
}

// handleObservedRelease returns one release built from its stamps, for a caller
// whose read of Helm's storage was denied. It reads no Secret.
func (h *Handlers) handleObservedRelease(w http.ResponseWriter, r *http.Request) {
	scope := h.objectScope(r)
	if scope == nil {
		writeInventoryError(w, r, ErrObjectsUnavailable)
		return
	}
	detail, err := GetObservedRelease(r.Context(), scope, chi.URLParam(r, "namespace"), chi.URLParam(r, "name"))
	if err != nil {
		writeInventoryError(w, r, err)
		return
	}
	if detail == nil {
		writeError(w, http.StatusNotFound, "no release found on the objects you can read")
		return
	}
	writeJSON(w, detail)
}

func (h *Handlers) objectScope(r *http.Request) *ObjectScope {
	if h.ObjectScope == nil {
		return nil
	}
	return h.ObjectScope(r)
}

func writeInventoryError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(r.Context().Err(), context.Canceled):
		// The caller left; this is not a Helm failure.
	case errors.Is(err, ErrObjectsUnavailable):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrAccessCheckFailed):
		writeErrorCode(w, http.StatusServiceUnavailable, string(readreason.UserPermissionCheckFailed), err.Error())
	case errors.Is(err, ErrConnectionChanged):
		writeErrorCode(w, http.StatusConflict, string(readreason.ConnectionChanged), err.Error())
	default:
		log.Printf("[helm] Failed to read Helm inventory %s: %v", r.URL.Path, err)
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// handleGetRelease returns details for a specific release
func (h *Handlers) handleGetRelease(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	user := userCreds(r)
	release, err := client.GetReleaseAsUser(r.Context(), namespace, name, user, h.objectScope(r))
	if err != nil {
		writeGetReleaseError(w, err)
		return
	}
	EnrichHookDiagnosticsWithClusterEvidence(r.Context(), release, k8s.ClientFromContext(r.Context()))

	writeJSON(w, release)
}

// writeGetReleaseError tags only the caller's own denial, which is what tells
// the UI to show the release from its objects instead. Any other 403 is Radar's
// access failing, and the same fallback would hide that behind a permissions
// note. A release in a namespace blocked in Radar is untagged
// too, since the caller's permissions are not the reason; the UI knows that
// refusal by its text and says why Radar won't read it.
func writeGetReleaseError(w http.ResponseWriter, err error) {
	refusal, blocked := k8s.BlockedRefusalIn(err.Error())
	switch {
	case blocked:
		writeError(w, http.StatusForbidden, refusal)
	case ReleaseReadDeniedForCaller(err):
		message := "insufficient permissions to get Helm release"
		if _, _, refused := k8s.RadarRefusal(err); refused {
			// Keeps the release_read_denied code the list fallback keys on,
			// and lets the payload name the ceiling's reason.
			message += ": " + err.Error()
		}
		writeErrorCode(w, http.StatusForbidden, ReleaseReadDeniedCode, message)
	case IsForbiddenError(err):
		writeError(w, http.StatusForbidden, "insufficient permissions to get Helm release")
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// handleGetManifest returns the rendered manifest for a release. Read as
// the caller: Helm stores releases as Secrets, so Kubernetes RBAC on Secrets
// decides who can see it.
func (h *Handlers) handleGetManifest(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	// Optional revision parameter
	revision := 0
	if revStr := r.URL.Query().Get("revision"); revStr != "" {
		if rev, err := strconv.Atoi(revStr); err == nil {
			revision = rev
		}
	}

	user := userCreds(r)
	manifest, err := client.GetManifestAsUser(r.Context(), namespace, name, revision, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}

	// Return as plain text YAML
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(manifest))
}

// handleGetValues returns the values for a release, read as the caller.
func (h *Handlers) handleGetValues(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	allValues := r.URL.Query().Get("all") == "true"
	revision := 0
	if revStr := r.URL.Query().Get("revision"); revStr != "" {
		rev, err := strconv.Atoi(revStr)
		if err != nil || rev <= 0 {
			writeError(w, http.StatusBadRequest, "invalid revision parameter")
			return
		}
		revision = rev
	}

	user := userCreds(r)
	values, err := client.GetValuesRevisionAsUser(r.Context(), namespace, name, allValues, revision, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}

	writeJSON(w, values)
}

// handleGetValuesDiff returns a values diff between two release revisions.
func (h *Handlers) handleGetValuesDiff(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	rev1, rev2, ok := parseRevisionPair(w, r)
	if !ok {
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	allValues := r.URL.Query().Get("all") == "true"
	user := userCreds(r)
	diff, err := client.GetValuesDiffAsUser(r.Context(), namespace, name, rev1, rev2, allValues, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}
	writeJSON(w, diff)
}

// handleGetDiff returns the diff between two revisions.
func (h *Handlers) handleGetDiff(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	rev1, rev2, ok := parseRevisionPair(w, r)
	if !ok {
		return
	}

	user := userCreds(r)
	diff, err := client.GetManifestDiffAsUser(r.Context(), namespace, name, rev1, rev2, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}

	writeJSON(w, diff)
}

// handleGetNotesDiff returns a release notes diff between two revisions.
func (h *Handlers) handleGetNotesDiff(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	rev1, rev2, ok := parseRevisionPair(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	user := userCreds(r)
	diff, err := client.GetNotesDiffAsUser(r.Context(), namespace, name, rev1, rev2, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}
	writeJSON(w, diff)
}

// handleGetHooksDiff returns a release hook metadata diff between two revisions.
func (h *Handlers) handleGetHooksDiff(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	rev1, rev2, ok := parseRevisionPair(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	user := userCreds(r)
	diff, err := client.GetHooksDiffAsUser(r.Context(), namespace, name, rev1, rev2, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}
	writeJSON(w, diff)
}

// handleGetResourceDiff returns added/removed rendered resources between revisions.
func (h *Handlers) handleGetResourceDiff(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	rev1, rev2, ok := parseRevisionPair(w, r)
	if !ok {
		return
	}
	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")
	user := userCreds(r)
	diff, err := client.GetResourceDiffAsUser(r.Context(), namespace, name, rev1, rev2, user)
	if err != nil {
		writeReleaseReadError(w, err)
		return
	}
	writeJSON(w, diff)
}

func parseRevisionPair(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	rev1Str := r.URL.Query().Get("revision1")
	rev2Str := r.URL.Query().Get("revision2")
	if rev1Str == "" || rev2Str == "" {
		writeError(w, http.StatusBadRequest, "revision1 and revision2 parameters are required")
		return 0, 0, false
	}
	rev1, err := strconv.Atoi(rev1Str)
	if err != nil || rev1 <= 0 {
		writeError(w, http.StatusBadRequest, "invalid revision1 parameter")
		return 0, 0, false
	}
	rev2, err := strconv.Atoi(rev2Str)
	if err != nil || rev2 <= 0 {
		writeError(w, http.StatusBadRequest, "invalid revision2 parameter")
		return 0, 0, false
	}
	if rev1 == rev2 {
		writeError(w, http.StatusBadRequest, "revision1 and revision2 must differ")
		return 0, 0, false
	}
	return rev1, rev2, true
}

// handleCheckUpgrade checks if a newer version is available
func (h *Handlers) handleCheckUpgrade(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	user := userCreds(r)
	info, err := client.CheckForUpgradeAsUser(r.Context(), namespace, name, user)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, info)
}

// handleAvailableVersions returns the newest-first list of chart versions this
// release could be upgraded/downgraded to, so the upgrade dialog can offer a
// specific target version. Returns [] when the source can't be resolved.
func (h *Handlers) handleAvailableVersions(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	user := userCreds(r)
	versions, err := client.AvailableVersionsAsUser(r.Context(), namespace, name, user)
	if err != nil {
		if IsForbiddenError(err) {
			writeError(w, http.StatusForbidden, "insufficient permissions to read Helm release")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if versions == nil {
		versions = []string{}
	}
	writeJSON(w, versions)
}

// handleBatchUpgradeCheck checks all releases for upgrades at once
func (h *Handlers) handleBatchUpgradeCheck(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespaces, ok := h.listNamespaces(r)
	if !ok {
		writeJSON(w, &BatchUpgradeInfo{Releases: map[string]*UpgradeInfo{}})
		return
	}

	user := userCreds(r)
	info, err := client.BatchCheckUpgradesAcrossNamespaces(r.Context(), namespaces, user)
	if err != nil {
		if errors.Is(r.Context().Err(), context.Canceled) {
			return // the caller left; this is not a Helm failure
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, info)
}

// handleRollback rolls back a release to a previous revision
func (h *Handlers) handleRollback(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	revStr := r.URL.Query().Get("revision")
	if revStr == "" {
		writeError(w, http.StatusBadRequest, "revision parameter is required")
		return
	}

	revision, err := strconv.Atoi(revStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid revision parameter")
		return
	}

	auth.AuditLog(r, namespace, name)
	cfg, err := client.actionConfigForWrite(r.Context(), namespace)
	if err == nil {
		err = client.rollbackWith(cfg, name, revision)
	}
	if err != nil {
		if IsForbiddenError(err) {
			writeHelmForbidden(w, "rollback Helm release", err)
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, operationDone("status", "success", "Rollback completed", failedDeletions(cfg)))
}

// handleRollbackStream rolls back a release with SSE progress streaming
func (h *Handlers) handleRollbackStream(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	revStr := r.URL.Query().Get("revision")
	if revStr == "" {
		writeError(w, http.StatusBadRequest, "revision parameter is required")
		return
	}

	revision, err := strconv.Atoi(revStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid revision parameter")
		return
	}

	// Set up SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	auth.AuditLog(r, namespace, name)
	streamRollback(w, r, flusher, func(progressCh chan<- InstallProgress) ([]FailedDeletion, error) {
		cfg, err := client.actionConfigForWrite(r.Context(), namespace)
		if err != nil {
			return nil, err
		}
		err = client.rollbackWithProgressUsing(cfg, name, revision, progressCh)
		return failedDeletions(cfg), err
	})
}

// changeResult is the outcome of a streamed upgrade or rollback.
type changeResult struct {
	failed []FailedDeletion
	err    error
}

func streamRollback(w http.ResponseWriter, r *http.Request, flusher http.Flusher, rollback func(chan<- InstallProgress) ([]FailedDeletion, error)) {
	progressCh := make(chan InstallProgress, 10)
	// The action can outlive a disconnected client; the receiver must not close the producer's channel.
	resultCh := make(chan changeResult, 1)
	go func() {
		failed, err := rollback(progressCh)
		resultCh <- changeResult{failed, err}
	}()

	for {
		select {
		case progress, ok := <-progressCh:
			if !ok {
				return
			}
			event := map[string]any{
				"type":    "progress",
				"phase":   progress.Phase,
				"message": progress.Message,
			}
			if progress.Detail != "" {
				event["detail"] = progress.Detail
			}
			data, _ := json.Marshal(event)
			w.Write([]byte("data: " + string(data) + "\n\n"))
			flusher.Flush()

		case result := <-resultCh:
			if err := result.err; err != nil {
				event := map[string]any{
					"type":    "error",
					"message": err.Error(),
				}
				data, _ := json.Marshal(event)
				w.Write([]byte("data: " + string(data) + "\n\n"))
			} else {
				event := operationDone("type", "complete", "Rollback completed successfully", result.failed)
				data, _ := json.Marshal(event)
				w.Write([]byte("data: " + string(data) + "\n\n"))
			}
			flusher.Flush()
			return

		case <-r.Context().Done():
			return
		}
	}
}

// handleUninstall removes a release
func (h *Handlers) handleUninstall(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	auth.AuditLog(r, namespace, name)
	cfg, err := client.actionConfigForWrite(r.Context(), namespace)
	if err == nil {
		err = client.uninstallWith(cfg, name)
	}
	if err != nil {
		log.Printf("[helm] Failed to uninstall %q/%q: %s", namespace, name, redaction.RedactKnownSecrets(err.Error()))
		writeUninstallError(w, err)
		return
	}

	writeJSON(w, map[string]string{"status": "success", "message": "Release uninstalled"})
}

// handleUpgrade upgrades a release to a new version
func (h *Handlers) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	version := r.URL.Query().Get("version")
	if version == "" {
		writeError(w, http.StatusBadRequest, "version parameter is required")
		return
	}
	repositoryName := r.URL.Query().Get("repository")

	req, err := decodeUpgradeRequest(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid upgrade request")
		return
	}
	if !validSourceUpgradeRoute(w, r, req) {
		return
	}
	auth.AuditLog(r, namespace, name)
	failed, err := client.upgradeRequest(r.Context(), namespace, name, version, repositoryName, req, func(string, string, string) {})
	if err != nil {
		if IsForbiddenError(err) {
			writeHelmForbidden(w, "upgrade Helm release", err)
			return
		}
		writeChartSourceOperationError(w, err, "upgrade", namespace, name)
		return
	}

	writeJSON(w, operationDone("status", "success", "Upgrade completed", failed))
}

// handleUpgradeStream upgrades a release with SSE progress streaming
func (h *Handlers) handleUpgradeStream(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	version := r.URL.Query().Get("version")
	if version == "" {
		writeError(w, http.StatusBadRequest, "version parameter is required")
		return
	}
	repositoryName := r.URL.Query().Get("repository")

	req, err := decodeUpgradeRequest(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	if !validSourceUpgradeRoute(w, r, req) {
		return
	}
	// Set up SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	progressCh := make(chan InstallProgress, 10)
	// An upgrade may finish after the client disconnects; the receiver must not close the producer's channel.

	auth.AuditLog(r, namespace, name)
	resultCh := make(chan changeResult, 1)
	go func() {
		failed, err := client.upgradeRequest(r.Context(), namespace, name, version, repositoryName, req, progressSender(progressCh))
		resultCh <- changeResult{failed, err}
	}()

	for {
		select {
		case progress, ok := <-progressCh:
			if !ok {
				return
			}
			event := map[string]any{
				"type":    "progress",
				"phase":   progress.Phase,
				"message": progress.Message,
			}
			if progress.Detail != "" {
				event["detail"] = progress.Detail
			}
			data, _ := json.Marshal(event)
			w.Write([]byte("data: " + string(data) + "\n\n"))
			flusher.Flush()

		case result := <-resultCh:
			if err := result.err; err != nil {
				event := map[string]any{
					"type":      "error",
					"message":   err.Error(),
					"errorCode": sourceErrorCode(err),
				}
				data, _ := json.Marshal(event)
				w.Write([]byte("data: " + string(data) + "\n\n"))
			} else {
				event := operationDone("type", "complete", "Upgrade completed successfully", result.failed)
				data, _ := json.Marshal(event)
				w.Write([]byte("data: " + string(data) + "\n\n"))
			}
			flusher.Flush()
			return

		case <-r.Context().Done():
			return
		}
	}
}

// handlePreviewValues previews the effect of new values on a release. It is
// the first step of applying them and can fetch a chart version from a
// repository, so it needs the same permission as the write.
func (h *Handlers) handlePreviewValues(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	var req ApplyValuesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	if !validSourceUpgradeRoute(w, r, req) {
		return
	}
	user := userCreds(r)
	var preview *ValuesPreviewResponse
	var err error
	if req.SourceUpgrade != nil {
		cfg, cfgErr := client.actionConfigForRequest(r.Context(), namespace, user)
		if cfgErr != nil {
			writeReleaseReadError(w, cfgErr)
			return
		}
		preview, err = client.sourceUpgradeWith(cfg, name, req.Version, req.Values, *req.SourceUpgrade, true, func(string, string, string) {})
	} else {
		preview, err = client.PreviewValuesChangeAsUser(r.Context(), namespace, name, req.Values, req.Version, req.Repository, user)
	}

	if err != nil {
		writeChartSourceOperationError(w, err, "preview-upgrade", namespace, name)
		return
	}

	writeJSON(w, preview)
}

// handleApplyValues applies new values to a release
func (h *Handlers) handleApplyValues(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, chi.URLParam(r, "namespace")) {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	namespace := chi.URLParam(r, "namespace")
	name := chi.URLParam(r, "name")

	req, err := decodeApplyValuesRequest(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	auth.AuditLog(r, namespace, name)
	cfg, err := client.actionConfigForWrite(r.Context(), namespace)
	if err == nil {
		err = client.applyValuesWith(cfg, name, req.Values)
	}
	if err != nil {
		if IsForbiddenError(err) {
			writeHelmForbidden(w, "apply Helm values", err)
			return
		}
		writeChartSourceOperationError(w, err, "apply-values", namespace, name)
		return
	}

	writeJSON(w, operationDone("status", "success", "Values applied successfully", failedDeletions(cfg)))
}

// ============================================================================
// Chart Browser Handlers
// ============================================================================

// handleListRepositories returns all configured Helm repositories
func (h *Handlers) handleListRepositories(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	repos, err := client.ListRepositories()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, repos)
}

func (h *Handlers) handleAddRepository(w http.ResponseWriter, r *http.Request) {
	if h.ConfigWriteAllowed != nil && !h.ConfigWriteAllowed(w, r) {
		return
	}
	var req AddRepositoryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if (req.Namespace == "") != (req.ReleaseName == "") {
		writeError(w, http.StatusBadRequest, "namespace and releaseName must be supplied together")
		return
	}
	// Associating a release writes its storage Secret on the cluster.
	if req.Namespace != "" && h.AdmitWrite != nil {
		admitted, ok := h.AdmitWrite(w, r)
		if !ok {
			return
		}
		r = r.WithContext(admitted.Bind(r.Context()))
	}
	if !requireHelmWrite(w, r, req.Namespace) {
		return
	}
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}
	name, err := client.ensureClassicRepository(req.URL, req.Name)
	if err != nil {
		writeChartSourceOperationError(w, err, "add-repository", req.Namespace, req.ReleaseName)
		return
	}
	canonicalURL, err := canonicalClassicRepositoryURL(req.URL)
	if err != nil {
		writeChartSourceOperationError(w, err, "add-repository", req.Namespace, req.ReleaseName)
		return
	}
	if req.Namespace != "" {
		selected := ChartSourceCandidate{Type: "repository", Reference: name, URL: canonicalURL}
		if err := client.setSourceForWrite(r.Context(), req.Namespace, req.ReleaseName, selected); err != nil {
			writeChartSourceOperationError(w, err, "associate-repository", req.Namespace, req.ReleaseName)
			return
		}
	}
	writeJSON(w, map[string]string{"status": "success", "name": name})
}

func chartSourceErrorStatus(err error) int {
	switch {
	case errors.Is(err, errChartDigest):
		return http.StatusBadGateway
	case errors.Is(err, errSourceUnavailable):
		return http.StatusServiceUnavailable
	case errors.Is(err, driver.ErrReleaseNotFound):
		return http.StatusNotFound
	case isReleaseReadForbidden(err):
		return http.StatusForbidden
	case errors.Is(err, errRepositoryConflict), errors.Is(err, errReleaseChanging), errors.Is(err, errSourceRequired), errors.Is(err, errSourceConflict), errors.Is(err, errSourceAlreadyConfirmed):
		return http.StatusConflict
	case errors.Is(err, errInvalidChartSource), errors.Is(err, errInvalidRepositoryRequest):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeChartSourceOperationError(w http.ResponseWriter, err error, action, namespace, releaseName string) {
	status := chartSourceErrorStatus(err)
	if status >= 500 {
		log.Printf("[helm] %s %q/%q failed: %v", action, namespace, releaseName, err)
	}
	if code := sourceErrorCode(err); code != "" {
		writeErrorPayload(w, status, map[string]string{"error": err.Error(), "errorCode": code})
		return
	}
	writeError(w, status, err.Error())
}

// handleUpdateRepository updates the index for a specific repository. It
// mutates only the pod-local chart cache, not cluster state; requireHelmWrite
// gates it because a future install/upgrade depends on a fresh repo cache.
func (h *Handlers) handleUpdateRepository(w http.ResponseWriter, r *http.Request) {
	if !requireHelmWrite(w, r, "") {
		return
	}

	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	repoName := chi.URLParam(r, "name")
	if repoName == "" {
		writeError(w, http.StatusBadRequest, "repository name is required")
		return
	}

	if err := client.UpdateRepository(repoName); err != nil {
		writeChartSourceOperationError(w, err, "refresh-repository", "", repoName)
		return
	}

	writeJSON(w, map[string]string{"status": "success", "message": "Repository updated"})
}

// ociSourceRequest is the body for registering/unregistering an OCI chart source.
type ociSourceRequest struct {
	Source string `json:"source"`
}

// handleListOCISources returns the registered OCI chart-source prefixes.
func (h *Handlers) handleListOCISources(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, ListOCISources())
}

// handleAddOCISource registers an OCI chart-source prefix. The source list is
// shared Radar configuration that later upgrades resolve against, so it is
// gated as config (ConfigWriteAllowed), not as a cluster mutation.
func (h *Handlers) handleAddOCISource(w http.ResponseWriter, r *http.Request) {
	if h.ConfigWriteAllowed != nil && !h.ConfigWriteAllowed(w, r) {
		return
	}
	if !requireHelmWrite(w, r, "") {
		return
	}
	var req ociSourceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	sources, err := AddOCISource(req.Source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, sources)
}

// handleRemoveOCISource unregisters an OCI chart-source prefix.
func (h *Handlers) handleRemoveOCISource(w http.ResponseWriter, r *http.Request) {
	if h.ConfigWriteAllowed != nil && !h.ConfigWriteAllowed(w, r) {
		return
	}
	if !requireHelmWrite(w, r, "") {
		return
	}
	var req ociSourceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	sources, err := RemoveOCISource(req.Source)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, sources)
}

// handleSearchCharts searches for charts across all repositories
func (h *Handlers) handleSearchCharts(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	query := r.URL.Query().Get("query")
	allVersions := r.URL.Query().Get("allVersions") == "true"

	result, err := client.SearchCharts(query, allVersions)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, result)
}

// handleGetChartDetail returns detailed info about a chart (latest version)
func (h *Handlers) handleGetChartDetail(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	repoName := chi.URLParam(r, "repo")
	chartName := chi.URLParam(r, "chart")

	detail, err := client.GetChartDetail(repoName, chartName, "")
	if err != nil {
		writeChartSourceOperationError(w, err, "read-chart-detail", repoName, chartName)
		return
	}

	writeJSON(w, detail)
}

// handleGetChartDetailVersion returns detailed info about a specific chart version
func (h *Handlers) handleGetChartDetailVersion(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	repoName := chi.URLParam(r, "repo")
	chartName := chi.URLParam(r, "chart")
	version := chi.URLParam(r, "version")

	detail, err := client.GetChartDetail(repoName, chartName, version)
	if err != nil {
		writeChartSourceOperationError(w, err, "read-chart-detail", repoName, chartName)
		return
	}

	writeJSON(w, detail)
}

// handleInstall installs a new Helm release (non-streaming version)
func (h *Handlers) handleInstall(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	var req InstallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	// Validate required fields
	if req.ReleaseName == "" {
		writeError(w, http.StatusBadRequest, "releaseName is required")
		return
	}
	if req.Namespace == "" {
		writeError(w, http.StatusBadRequest, "namespace is required")
		return
	}
	if req.ChartName == "" {
		writeError(w, http.StatusBadRequest, "chartName is required")
		return
	}
	if req.Repository == "" {
		writeError(w, http.StatusBadRequest, "repository is required")
		return
	}
	// Before the chart is fetched: see requireHelmWrite.
	if !requireHelmWrite(w, r, req.Namespace) {
		return
	}

	auth.AuditLog(r, req.Namespace, req.ReleaseName)
	var release *HelmRelease
	cfg, err := client.actionConfigForWrite(r.Context(), req.Namespace)
	if err == nil {
		release, err = client.installWith(cfg, &req)
	}
	if err != nil {
		log.Printf("[helm] install %q/%q (chart=%q repo=%q) failed: %v", req.Namespace, req.ReleaseName, req.ChartName, req.Repository, err)
		writeInstallError(w, err)
		return
	}

	writeJSON(w, struct {
		*HelmRelease
		FailedDeletions []FailedDeletion `json:"failedDeletions,omitempty"`
	}{release, failedDeletions(cfg)})
}

// handleInstallStream installs a Helm release with SSE progress streaming
func (h *Handlers) handleInstallStream(w http.ResponseWriter, r *http.Request) {
	client := GetClient(r.Context())
	if client == nil {
		writeError(w, http.StatusServiceUnavailable, "Helm client not initialized")
		return
	}

	var req InstallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}

	// Validate required fields
	if req.ReleaseName == "" {
		writeError(w, http.StatusBadRequest, "releaseName is required")
		return
	}
	if req.Namespace == "" {
		writeError(w, http.StatusBadRequest, "namespace is required")
		return
	}
	if req.ChartName == "" {
		writeError(w, http.StatusBadRequest, "chartName is required")
		return
	}
	if req.Repository == "" {
		writeError(w, http.StatusBadRequest, "repository is required")
		return
	}
	// Before the chart is fetched: see requireHelmWrite.
	if !requireHelmWrite(w, r, req.Namespace) {
		return
	}

	// Set up SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// Create progress channel
	progressCh := make(chan InstallProgress, 10)
	// The action can outlive a disconnected client; the receiver must not close the producer's channel.

	// Start install in goroutine
	auth.AuditLog(r, req.Namespace, req.ReleaseName)
	resultCh := make(chan installResult, 1)
	go func() {
		var result installResult
		cfg, err := client.actionConfigForWrite(r.Context(), req.Namespace)
		if err == nil {
			result.release, err = client.installWithProgressUsing(cfg, &req, progressCh)
			result.failed = failedDeletions(cfg)
		}
		result.err = err
		resultCh <- result
	}()

	// Stream progress events
	for {
		select {
		case progress, ok := <-progressCh:
			if !ok {
				return
			}
			event := map[string]any{
				"type":    "progress",
				"phase":   progress.Phase,
				"message": progress.Message,
			}
			if progress.Detail != "" {
				event["detail"] = progress.Detail
			}
			data, _ := json.Marshal(event)
			w.Write([]byte("data: " + string(data) + "\n\n"))
			flusher.Flush()

		case result := <-resultCh:
			if result.err != nil {
				log.Printf("[helm] install %q/%q (chart=%q repo=%q) failed: %v", req.Namespace, req.ReleaseName, req.ChartName, req.Repository, result.err)
				data, _ := json.Marshal(installStreamErrorEvent(result.err))
				w.Write([]byte("data: " + string(data) + "\n\n"))
			} else {
				event := map[string]any{
					"type":    "complete",
					"release": result.release,
				}
				if len(result.failed) > 0 {
					event["failedDeletions"] = result.failed
				}
				data, _ := json.Marshal(event)
				w.Write([]byte("data: " + string(data) + "\n\n"))
			}
			flusher.Flush()
			return

		case <-r.Context().Done():
			return
		}
	}
}

type installResult struct {
	release *HelmRelease
	failed  []FailedDeletion
	err     error
}

// requireHelmWrite gates a Helm write whose release lives in namespace.
// Returns true if the request should proceed, false if an error was written.
//
// With a signed-in caller the write runs as that caller, so their own RBAC
// decides, not Radar's service account: Helm stores the release as a Secret in
// its namespace, so secrets/create there is the check. It runs before any chart
// is fetched, so a caller who could never install can't make Radar reach out to
// an arbitrary repository URL either. An empty namespace is a pod-local change
// (the chart cache, repository/OCI sources): signed-in callers skip this gate,
// while existing configuration ownership/mode checks still apply where required.
//
// Without auth Helm runs with Radar's Kubernetes credentials. Release operations
// check secrets/create in their target namespace; global source/cache operations
// retain the current-scope capability check. The disable flag refuses both.
func requireHelmWrite(w http.ResponseWriter, r *http.Request, namespace string) bool {
	status, err := CheckWritePermission(r.Context(), namespace)
	if err != nil {
		log.Printf("[helm] Failed to authorize write %q/%q: %v", namespace, r.PathValue("name"), err)
		var refusal *k8s.CapabilityRefusal
		if errors.As(err, &refusal) {
			writeCapabilityRefusal(w, refusal)
			return false
		}
		writeError(w, status, err.Error())
		return false
	}
	// A signed-in user's repository and source management reads nothing from
	// the cluster, so a missing or replaced connection doesn't invalidate it.
	if namespace == "" && pkgauth.UserFromContext(r.Context()) != nil {
		return true
	}
	return stillAdmitted(w, r)
}

func writeJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeErrorPayload(w, status, map[string]string{"error": message})
}

func writeErrorPayload(w http.ResponseWriter, status int, payload map[string]string) {
	message := payload["error"]
	if k8s.IsUserTokenRequired(message) {
		writeUserTokenRequired(w, message)
		return
	}
	// Handlers flatten the storage error into their own messages, so the
	// policy refusal is recognised by its text, as the token refusal above is.
	// It is configuration, not a failure, so it isn't recorded as one.
	if status >= 500 && strings.Contains(message, k8s.SecretCollectionDisabledMessage) {
		payload["error_code"] = string(readreason.RadarKindNotCollected)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		json.NewEncoder(w).Encode(payload)
		return
	}
	body := map[string]any{}
	for k, v := range payload {
		body[k] = v
	}
	incomplete := payload["error_code"] == UninstallIncompleteCode
	// An incomplete uninstall can hold several failures, so what would fix one
	// doesn't speak for all.
	if refusal, ok := k8s.ImpersonationRefusal(w, message); ok && !incomplete {
		status = refusal.Status
		if payload["error_code"] == "" && refusal.Code != "" {
			body["error_code"] = refusal.Code
		}
		if refusal.Need != nil {
			body["ceiling"] = refusal.Need
		}
	}
	if status >= 500 && k8s.FlagIfClusterUnreachable(message) {
		status = http.StatusServiceUnavailable
	}
	if status >= 500 {
		recorded := message
		if incomplete {
			// Everyone who can open diagnostics reads this log, and the
			// reasons name resources only the caller may be allowed to see.
			recorded, _, _ = strings.Cut(message, "\n\n")
		}
		errorlog.Record("helm", "error", "%s", recorded)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func writeUserTokenRequired(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	json.NewEncoder(w).Encode(map[string]string{"error": message, "reason": pkgauth.UserTokenRequiredReason})
}

func writeCapabilityRefusal(w http.ResponseWriter, refusal *k8s.CapabilityRefusal) {
	body := map[string]any{"error": refusal.Message, "error_code": refusal.Code}
	if refusal.Need != nil {
		body["ceiling"] = refusal.Need
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(refusal.Status)
	json.NewEncoder(w).Encode(body)
}

func writeErrorCode(w http.ResponseWriter, status int, code, message string) {
	writeErrorPayload(w, status, map[string]string{"error": message, "error_code": code})
}

// ============================================================================
// ArtifactHub Handlers
// ============================================================================

// handleArtifactHubSearch searches for charts on ArtifactHub
func (h *Handlers) handleArtifactHubSearch(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	if query == "" {
		query = "*" // Search all
	}

	// Parse pagination params
	offset := 0
	limit := 60
	if offsetStr := r.URL.Query().Get("offset"); offsetStr != "" {
		if val, err := strconv.Atoi(offsetStr); err == nil {
			offset = val
		}
	}
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if val, err := strconv.Atoi(limitStr); err == nil && val > 0 && val <= 100 {
			limit = val
		}
	}

	// Parse filters
	official := r.URL.Query().Get("official") == "true"
	verified := r.URL.Query().Get("verified") == "true"

	// Parse sort parameter (relevance, stars, last_updated)
	sort := r.URL.Query().Get("sort")

	result, err := SearchArtifactHub(query, offset, limit, official, verified, sort)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, result)
}

// handleArtifactHubChart gets chart details from ArtifactHub (latest version)
func (h *Handlers) handleArtifactHubChart(w http.ResponseWriter, r *http.Request) {
	repoName := chi.URLParam(r, "repo")
	chartName := chi.URLParam(r, "chart")

	detail, err := GetArtifactHubChart(repoName, chartName, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, detail)
}

// handleArtifactHubChartVersion gets chart details from ArtifactHub for a specific version
func (h *Handlers) handleArtifactHubChartVersion(w http.ResponseWriter, r *http.Request) {
	repoName := chi.URLParam(r, "repo")
	chartName := chi.URLParam(r, "chart")
	version := chi.URLParam(r, "version")

	detail, err := GetArtifactHubChart(repoName, chartName, version)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, detail)
}
