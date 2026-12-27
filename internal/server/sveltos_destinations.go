package server

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/clusterid"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/urlutil"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/workqueue"
)

// Registration lists use the caller's permissions. Like Argo destinations,
// the connection facts use Radar's own identity, even on a shared listener.
func (s *Server) handleSveltosDestinations(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	ctx := r.Context()
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()
	changed := func() bool {
		if !k8s.StillBound(ctx) || cache != conn.ResourceCache() {
			s.writeCollectionFailure(w, "sveltosclusters", errReadHandlesChanged)
			return true
		}
		return false
	}
	if changed() {
		return
	}
	discovery := conn.Discovery()
	if cache == nil {
		s.writeNotConnected(w)
		return
	}
	if discovery == nil || discovery.ResourceDiscovery == nil || conn.DynamicResourceCache() == nil {
		s.writeReadFailure(w, "sveltosclusters", dynamicPlanFailure("sveltosclusters", readreason.KindSyncPending), nil)
		return
	}
	sc := schema.GroupKind{Group: sveltos.ClusterGroup, Kind: "SveltosCluster"}
	if _, served := discovery.GetGVRWithGroup(sc.Kind, sc.Group); !served {
		failure := dynamicPlanFailure(sc.Kind, readreason.KindSyncPending)
		if discovery.AllKindsConfirmedAbsent(sc) {
			failure = readFailuref(readreason.KindUnknown, "SveltosCluster is not served")
		}
		s.writeReadFailure(w, sc.Kind, failure, nil)
		return
	}
	target, code := s.namespaceListTarget(r, cache, parseNamespaces(r.URL.Query()))
	capi := schema.GroupKind{Group: "cluster.x-k8s.io", Kind: "Cluster"}
	_, capiServed := discovery.GetGVRWithGroup(capi.Kind, capi.Group)
	out := sveltos.Destinations{Coverage: map[string]resourceapi.Coverage{}}
	var registrations []*unstructured.Unstructured
	for _, k := range []schema.GroupKind{sc, capi} {
		if code != "" || readscope.NoNamespaceAccess(target.namespaces) {
			failure := noAccessFailure(readFailuref(readreason.UserNoNamespaceAccess, "no namespace access"), target, code == readreason.UserPermissionCheckFailed)
			body, _ := readErrorBody(k.Kind, failure, &target)
			out.Coverage[k.Kind] = *body.Coverage
			continue
		}
		served := k == sc || capiServed
		if !served && discovery.AllKindsConfirmedAbsent(k) {
			out.Coverage[k.Kind] = target.coverage(nil, nil)
			continue
		}
		rows, coverage := s.listRegistrations(r, cache, target, k, served)
		out.Coverage[k.Kind] = coverage
		registrations = append(registrations, rows...)
	}
	if changed() {
		return
	}
	live, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out.Destinations = resolveRegistrations(ctx, live, conn, cache, registrations)
	if ctx.Err() != nil {
		return
	}
	slices.SortFunc(out.Destinations, func(a, b sveltos.Destination) int {
		return strings.Compare(a.Registration.Key(), b.Registration.Key())
	})
	if !changed() {
		s.writeJSON(w, out)
	}
}

func (s *Server) listRegistrations(r *http.Request, cache *k8s.ResourceCache, target listTarget, k schema.GroupKind, served bool) ([]*unstructured.Unstructured, resourceapi.Coverage) {
	kind, group := k.Kind, k.Group
	partial := func(err error) ([]*unstructured.Unstructured, resourceapi.Coverage) {
		body, _ := readErrorBody(kind, err, &target)
		return nil, *body.Coverage
	}
	if !served {
		return partial(dynamicPlanFailure(kind, readreason.KindSyncPending))
	}
	authz, failure := s.preflightResourceList(r, kind, group, target.namespaces)
	target = target.withGaps(authz.gaps)
	if failure != nil {
		return partial(failure)
	}
	list, err := readDynamicResourceList(r, cache, kind, group, authz.namespaces, target.explicit, resourceListHardLimit)
	if list.narrowed {
		target = target.narrowedByCollection(list.collected, list.uncovered)
	}
	if err != nil {
		return partial(err)
	}
	return list.rows, target.coverage(list.read, list.gaps)
}

// connectionSource says where Sveltos finds a registration's API server.
// Secrets are in the registration's namespace. With no kubeconfigKey, the
// Secret must hold a single key. The CA Secret's key is always ca.crt.
type connectionSource struct {
	endpoint         string
	caSecret         string
	kubeconfigSecret string
	kubeconfigKey    string
	pullMode         bool
}

// registrationSource follows Sveltos's order: workload identity, pull mode, kubeconfig.
func registrationSource(u *unstructured.Unstructured) connectionSource {
	if u.GetKind() == "Cluster" {
		return connectionSource{kubeconfigSecret: u.GetName() + "-kubeconfig", kubeconfigKey: "value"}
	}
	field := func(path ...string) string {
		value, _, _ := unstructured.NestedString(u.Object, append([]string{"spec"}, path...)...)
		return value
	}
	if identity, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "workloadIdentity"); identity != nil {
		return connectionSource{endpoint: field("workloadIdentity", "endpoint"), caSecret: field("workloadIdentity", "caSecretRef", "name")}
	}
	if pull, _, _ := unstructured.NestedBool(u.Object, "spec", "pullMode"); pull {
		return connectionSource{pullMode: true}
	}
	return connectionSource{kubeconfigSecret: sveltos.DescribeObject(u).KubeconfigSecret, kubeconfigKey: field("kubeconfigKeyName")}
}

func resolveRegistrations(ctx, live context.Context, conn *k8s.Connection, cache *k8s.ResourceCache, registrations []*unstructured.Unstructured) []sveltos.Destination {
	rows := make([]sveltos.Destination, len(registrations))
	sources := make([]connectionSource, len(rows))

	// Group by Secret so shared references see one version without retaining the whole fleet's credentials.
	groups := make(map[types.NamespacedName][]int)
	for i, u := range registrations {
		row := &rows[i]
		ref := resourceid.NewRef(resourceid.GroupFromAPIVersion(u.GetAPIVersion()), u.GetKind(), u.GetNamespace(), u.GetName())
		row.Registration = ref
		source := registrationSource(u)
		sources[i] = source
		if source.kubeconfigSecret == "" {
			if source.pullMode {
				row.UnresolvedReason = sveltos.DestinationPullMode
				continue
			}
			*row = registrationEndpoint(source.endpoint, nil)
			row.Registration = ref
			if source.caSecret == "" || row.Server == "" {
				continue
			}
		}
		key := types.NamespacedName{Namespace: u.GetNamespace(), Name: cmp.Or(source.kubeconfigSecret, source.caSecret)}
		groups[key] = append(groups[key], i)
	}
	keys := slices.Collect(maps.Keys(groups))
	workqueue.ParallelizeUntil(ctx, 6, len(keys), func(i int) {
		key := keys[i]
		data, reason := registrationSecret(live, conn, cache, key.Namespace, key.Name)
		resolveSecretGroup(ctx, groups[key], sources, rows, data, reason)
	})
	return rows
}

func resolveSecretGroup(ctx context.Context, indices []int, sources []connectionSource, rows []sveltos.Destination, data map[string][]byte, reason sveltos.DestinationReason) {
	configs := make(map[string]sveltos.Destination)
	fingerprints := sync.OnceValue(func() []string { return clusterid.CAFingerprints(data["ca.crt"]) })
	for _, i := range indices {
		if ctx.Err() != nil {
			return
		}
		row := &rows[i]
		if sources[i].caSecret != "" {
			row.CAFingerprints = fingerprints()
			continue
		}
		if reason != "" {
			row.UnresolvedReason = reason
			continue
		}
		key := sources[i].kubeconfigKey
		if key == "" {
			if len(data) > 1 {
				row.UnresolvedReason = sveltos.DestinationAmbiguousKey
				continue
			}
			for name := range data {
				key = name
			}
		}
		if len(data[key]) == 0 {
			row.UnresolvedReason = sveltos.DestinationNoKubeconfig
			continue
		}
		dest, ok := configs[key]
		if !ok {
			dest = kubeconfigDestination(data[key])
			configs[key] = dest
		}
		dest.Registration = row.Registration
		*row = dest
	}
}

func kubeconfigDestination(raw []byte) sveltos.Destination {
	// Never build a REST client or propagate parse errors: they can quote credentials.
	cfg, err := clientcmd.Load(raw)
	if err != nil || clientcmdapi.IsConfigEmpty(cfg) {
		return sveltos.Destination{UnresolvedReason: sveltos.DestinationNoKubeconfig}
	}
	current := cfg.Contexts[cfg.CurrentContext]
	if cfg.CurrentContext == "" || current == nil || current.Cluster == "" || cfg.Clusters[current.Cluster] == nil {
		return sveltos.Destination{UnresolvedReason: sveltos.DestinationNoServer}
	}
	cluster := cfg.Clusters[current.Cluster]
	ca := cluster.CertificateAuthorityData
	if cluster.InsecureSkipTLSVerify {
		ca = nil
	}
	return registrationEndpoint(cluster.Server, ca)
}

func registrationEndpoint(endpoint string, ca []byte) sveltos.Destination {
	if endpoint == "" {
		return sveltos.Destination{UnresolvedReason: sveltos.DestinationNoServer}
	}
	server, path := urlutil.SplitServer(endpoint)
	if server == "" {
		return sveltos.Destination{UnresolvedReason: sveltos.DestinationInvalidServer}
	}
	return sveltos.Destination{Server: server, PathHash: path, CAFingerprints: clusterid.CAFingerprints(ca)}
}

func registrationSecret(ctx context.Context, conn *k8s.Connection, cache *k8s.ResourceCache, ns, name string) (map[string][]byte, sveltos.DestinationReason) {
	if k8s.OwnSecretReadBlocked(nil) || ns == "" || ns == k8s.ProtectedNamespace() {
		return nil, sveltos.DestinationSecretUnreadable
	}
	if len(validation.IsDNS1123Subdomain(name)) != 0 {
		return nil, sveltos.DestinationNoKubeconfig
	}
	if obj, found, ok := cache.ReadableObject(k8score.Secrets, ns, name); ok {
		if !found {
			return nil, sveltos.DestinationNoKubeconfig
		}
		return obj.(*corev1.Secret).Data, ""
	}
	client := conn.ClientInterface()
	if client == nil || ctx.Err() != nil || !k8s.StillBound(ctx) || cache != conn.ResourceCache() {
		return nil, sveltos.DestinationSecretUnreadable
	}
	secret, err := client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if ctx.Err() != nil {
		return nil, sveltos.DestinationSecretUnreadable
	}
	if apierrors.IsNotFound(err) {
		return nil, sveltos.DestinationNoKubeconfig
	}
	if err != nil {
		return nil, sveltos.DestinationSecretUnreadable
	}
	return secret.Data, ""
}
