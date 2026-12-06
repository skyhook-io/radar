package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/clusterid"
	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

type sveltosDestination struct {
	Kind             string   `json:"kind"`
	Namespace        string   `json:"namespace"`
	Name             string   `json:"name"`
	Server           string   `json:"server"`
	PathHash         string   `json:"pathHash"`
	CAFingerprints   []string `json:"caFingerprints"`
	IdentitySource   string   `json:"identitySource"`
	UnresolvedReason string   `json:"unresolvedReason,omitempty"`
}

type sveltosDestinationsCompleteness struct {
	Status string `json:"status"`
}

type sveltosDestinationsResponse struct {
	Destinations []sveltosDestination            `json:"destinations"`
	Completeness sveltosDestinationsCompleteness `json:"completeness"`
}

type sveltosDestinationTarget struct {
	ref        resourceid.Ref
	pullMode   bool
	endpoint   string
	secretName string
	secretKey  string
}

// GET /api/sveltos/destinations gates each registration source on the signed-in
// caller's list access. SveltosCluster and Profile are checked per namespace
// and ClusterProfile at cluster scope. CAPI targets come from readable profiles.
// Completeness is namespace-scoped when a pin, caller access, or collection
// narrows the namespaces read, and restricted when a kind's read is denied.
// Without auth, discovery and reads use Radar's own Kubernetes access under
// the API's browser origin guard. Kubeconfig Secret reads for visible targets
// use Radar's identity and honor the operator's Secret policy in every mode.
// Radar makes no connection to the destination. Derived identity fields include
// scheme, host, port, a path hash, and inline CA fingerprints.
func (s *Server) handleSveltosDestinations(w http.ResponseWriter, r *http.Request) {
	resp := sveltosDestinationsResponse{
		Destinations: []sveltosDestination{},
		Completeness: sveltosDestinationsCompleteness{Status: "complete"},
	}
	if s.noSveltosDestinations {
		resp.Completeness.Status = "restricted"
		s.writeJSON(w, resp)
		return
	}
	if !s.requireConnected(w) {
		return
	}

	ctx := r.Context()
	conn := k8s.BoundOrCurrent(ctx)
	cache, discovery, dc := conn.ResourceCache(), conn.Discovery(), conn.DynamicResourceCache()
	if cache == nil || discovery == nil || dc == nil {
		resp.Completeness.Status = "syncing"
		s.writeJSON(w, resp)
		return
	}
	budget := newSyncBudget(ctx)
	budget.bound, budget.readOnly, budget.discovery, budget.dynamicCache = true, true, discovery, dc
	var pin string
	if k8s.ForceNamespaceScope {
		pin = conn.NamespaceScopeTarget()
		resp.Completeness.Status = "namespace-scoped"
	}

	targets := map[resourceid.Ref]sveltosDestinationTarget{}
	for _, kind := range []integration.WorkspaceKind{
		{Kind: "SveltosCluster", Group: "lib.projectsveltos.io", Resource: "sveltosclusters"},
		{Kind: "ClusterProfile", Group: "config.projectsveltos.io", Resource: "clusterprofiles", ClusterScoped: true},
		{Kind: "Profile", Group: "config.projectsveltos.io", Resource: "profiles"},
	} {
		namespace := pin
		if kind.ClusterScoped {
			namespace = ""
		}
		items, status := s.readSveltosDestinationKind(r, cache, kind, namespace, budget)
		resp.Completeness.Status = mergeSveltosDestinationCompleteness(resp.Completeness.Status, status)
		for _, item := range items {
			if kind.Kind == "SveltosCluster" {
				target := sveltosRegisteredTarget(item)
				targets[target.ref] = target
				continue
			}
			for _, target := range sveltosCAPITargets(item, pin) {
				targets[target.ref] = target
			}
		}
	}

	ordered := make([]resourceid.Ref, 0, len(targets))
	for ref := range targets {
		ordered = append(ordered, ref)
	}
	slices.SortFunc(ordered, func(a, b resourceid.Ref) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	resp.Destinations = make([]sveltosDestination, len(ordered))
	client := conn.ClientInterface()
	lister := cache.Secrets()
	var readSecret func(context.Context, string, string) (*corev1.Secret, error)
	if client != nil || lister != nil {
		readSecret = func(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
			if lister != nil {
				if secret, err := lister.Secrets(namespace).Get(name); err == nil && !k8score.IsHelmReleaseSecret(secret) {
					return secret, nil
				}
			}
			if client != nil {
				return client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
			}
			return nil, errors.New("Secret client unavailable")
		}
	}
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range min(8, len(ordered)) {
		wg.Go(func() {
			for i := range jobs {
				resp.Destinations[i] = resolveSveltosDestination(ctx, readSecret, targets[ordered[i]])
			}
		})
	}
	for i := range ordered {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	s.writeJSON(w, resp)
}

func (s *Server) readSveltosDestinationKind(r *http.Request, cache *k8s.ResourceCache, kind integration.WorkspaceKind, namespace string, budget *syncBudget) ([]*unstructured.Unstructured, string) {
	if auth.UserFromContext(r.Context()) == nil {
		return readSveltosDestinationKindWithoutAuth(r.Context(), cache, kind, namespace, budget)
	}
	var namespaces []string
	if namespace != "" {
		namespaces = []string{namespace}
	}
	access, items := s.readWorkspaceKind(r, cache, kind, namespaces, []string{kind.Group}, budget)
	switch access.State {
	case integration.KindCoverageFull:
		if access.All {
			return items, "complete"
		}
		return items, "namespace-scoped"
	case integration.KindCoveragePartial:
		return items, "namespace-scoped"
	case integration.KindCoverageNotInstalled:
		return nil, sveltosDestinationDiscoveryCompleteness(kind.Group, budget)
	case integration.KindCoverageDenied, integration.KindCoverageUncached:
		return nil, "restricted"
	case integration.KindCoverageSyncing:
		return nil, "syncing"
	default:
		return nil, "unavailable"
	}
}

func readSveltosDestinationKindWithoutAuth(ctx context.Context, cache *k8s.ResourceCache, kind integration.WorkspaceKind, namespace string, budget *syncBudget) ([]*unstructured.Unstructured, string) {
	items, err := listDynamicSyncedWithin(ctx, cache, kind.Kind, kind.Group, namespace, budget)
	switch {
	case err == nil:
		return items, "complete"
	case errors.Is(err, k8s.ErrUnknownDynamicKind):
		return nil, sveltosDestinationDiscoveryCompleteness(kind.Group, budget)
	case !kind.ClusterScoped && namespace == "" && (errors.Is(err, integration.ErrDynamicNotSynced) || apierrors.IsForbidden(err)):
		dc, gvr, watched, ok := dynamicNamespaceWatches(ctx, kind, budget)
		if ok {
			read := false
			for _, ns := range watched {
				if dc.IsNamespaceSynced(gvr, ns) {
					part, err := listDynamicSyncedWithin(ctx, cache, kind.Kind, kind.Group, ns, budget)
					if err == nil {
						read = true
						items = append(items, part...)
					}
				}
			}
			if read {
				return items, "namespace-scoped"
			}
		}
	}
	switch {
	case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
		return nil, "restricted"
	case errors.Is(err, integration.ErrDynamicNotSynced):
		gvr, _ := budget.discovery.GetGVRWithGroup(kind.Kind, kind.Group)
		var target []string
		if namespace != "" {
			target = []string{namespace}
		}
		plan := readplan.Dynamic(budget.dynamicCache, gvr, target, kind.ClusterScoped)
		for _, partition := range plan.Partitions {
			switch partition.Verdict.Code {
			case readreason.KindSyncTimedOut, readreason.ReadError, readreason.ConnectionChanged:
				return nil, "unavailable"
			case readreason.RadarForbidden, readreason.RadarCredentialsRejected:
				return nil, "restricted"
			}
		}
		return nil, "syncing"
	default:
		return nil, "unavailable"
	}
}

func sveltosDestinationDiscoveryCompleteness(group string, budget *syncBudget) string {
	if budget.dynamicCache.GetDiscoveryStatus() != k8score.CRDDiscoveryComplete {
		return "syncing"
	}
	if budget.discovery.GroupHadPartialDiscovery(group) {
		return "unavailable"
	}
	return "complete"
}

func mergeSveltosDestinationCompleteness(a, b string) string {
	priority := []string{"complete", "namespace-scoped", "syncing", "restricted", "unavailable"}
	if slices.Index(priority, b) > slices.Index(priority, a) {
		return b
	}
	return a
}

func sveltosRegisteredTarget(obj *unstructured.Unstructured) sveltosDestinationTarget {
	t := sveltosDestinationTarget{ref: resourceid.Ref{Kind: "SveltosCluster", Namespace: obj.GetNamespace(), Name: obj.GetName()}}
	t.pullMode, _, _ = unstructured.NestedBool(obj.Object, "spec", "pullMode")
	t.endpoint, _, _ = unstructured.NestedString(obj.Object, "spec", "workloadIdentity", "endpoint")
	t.secretName, _, _ = unstructured.NestedString(obj.Object, "spec", "kubeconfigName")
	t.secretKey, _, _ = unstructured.NestedString(obj.Object, "spec", "kubeconfigKeyName")
	if t.secretName == "" {
		t.secretName = t.ref.Name + "-sveltos-kubeconfig"
	}
	return t
}

func sveltosCAPITargets(profile *unstructured.Unstructured, pin string) []sveltosDestinationTarget {
	matches, _, _ := unstructured.NestedSlice(profile.Object, "status", "matchingClusters")
	var targets []sveltosDestinationTarget
	for _, raw := range matches {
		ref, ok := raw.(map[string]any)
		if !ok || ref["kind"] != "Cluster" {
			continue
		}
		version, _ := ref["apiVersion"].(string)
		if resourceid.GroupFromAPIVersion(version) != "cluster.x-k8s.io" {
			continue
		}
		namespace, _ := ref["namespace"].(string)
		name, _ := ref["name"].(string)
		if name == "" || namespace == "" || pin != "" && namespace != pin {
			continue
		}
		targets = append(targets, sveltosDestinationTarget{
			ref:        resourceid.Ref{Kind: "Cluster", Namespace: namespace, Name: name},
			secretName: name + "-kubeconfig",
			secretKey:  "value",
		})
	}
	return targets
}

func resolveSveltosDestination(ctx context.Context, readSecret func(context.Context, string, string) (*corev1.Secret, error), target sveltosDestinationTarget) sveltosDestination {
	dest := sveltosDestination{
		Kind: target.ref.Kind, Namespace: target.ref.Namespace, Name: target.ref.Name,
		CAFingerprints: []string{},
	}
	if target.pullMode {
		dest.UnresolvedReason = "pull-mode"
		return dest
	}

	server, source := target.endpoint, "workloadIdentity"
	if server == "" {
		if readSecret == nil || k8s.OwnSecretReadBlocked(nil) {
			dest.UnresolvedReason = "secret-unreadable"
			return dest
		}
		secret, err := readSecret(ctx, target.ref.Namespace, target.secretName)
		if apierrors.IsNotFound(err) {
			dest.UnresolvedReason = "no-endpoint"
			return dest
		}
		if err != nil {
			dest.UnresolvedReason = "secret-unreadable"
			return dest
		}
		key := target.secretKey
		if key == "" {
			if len(secret.Data) > 1 {
				dest.UnresolvedReason = "ambiguous-key"
				return dest
			}
			for name := range secret.Data {
				key = name
			}
		}
		source = "kubeconfigSecret"
		if cluster := kubeconfigDestinationCluster(secret.Data[key], false); cluster != nil {
			server = cluster.Server
			if !cluster.InsecureSkipTLSVerify {
				dest.CAFingerprints = clusterid.CAFingerprints(cluster.CertificateAuthorityData)
			}
		}
	}
	if server == "" {
		dest.UnresolvedReason = "no-endpoint"
		return dest
	}
	sanitized, ok := sanitizeDestinationServer(server)
	if !ok {
		dest.UnresolvedReason = "invalid-url"
		return dest
	}
	u, _ := url.Parse(server)
	if path := u.Path; path != "" && path != "/" {
		dest.PathHash = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(path)))
	}
	dest.Server, dest.IdentitySource = sanitized, source
	return dest
}

// sveltosInstalled reports whether discovery lists the Sveltos management APIs
// the destination inventory reads: SveltosCluster registrations, or profiles,
// which can target Cluster API clusters. A managed cluster running only the
// Sveltos agent serves other lib.projectsveltos.io kinds (classifiers, health
// checks) and is not a management cluster. A miss counts as "not installed"
// only when discovery is complete; otherwise the answer is unknown.
func sveltosInstalled(discovery *k8s.ResourceDiscovery) *bool {
	if discovery == nil || discovery.ResourceDiscovery == nil {
		return nil
	}
	_, registrations := discovery.GetResourceWithGroup("SveltosCluster", "lib.projectsveltos.io")
	installed := registrations || discovery.HasGroup("config.projectsveltos.io")
	if !installed && !discovery.Complete() {
		return nil
	}
	return &installed
}
