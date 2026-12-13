package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/timeline"
	bp "github.com/skyhook-io/radar/pkg/audit"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/netpol"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/timeutil"
	topology "github.com/skyhook-io/radar/pkg/topology"
	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

// DashboardResponse is the aggregated response for the home dashboard
type DashboardResponse struct {
	Cluster                DashboardCluster                `json:"cluster"`
	Health                 DashboardHealth                 `json:"health"`
	Problems               []DashboardProblem              `json:"problems"`
	ResourceCounts         DashboardResourceCounts         `json:"resourceCounts"`
	RecentChanges          []DashboardChange               `json:"recentChanges"`
	TrafficSummary         *DashboardTrafficSummary        `json:"trafficSummary"`
	Metrics                *DashboardMetrics               `json:"metrics"`
	MetricsServerAvailable bool                            `json:"metricsServerAvailable"`
	CertificateHealth      *DashboardCertificateHealth     `json:"certificateHealth,omitempty"`
	NetworkPolicyCoverage  *DashboardNetworkPolicyCoverage `json:"networkPolicyCoverage,omitempty"`
	NodeVersionSkew        *k8s.VersionSkew                `json:"nodeVersionSkew,omitempty"`
	// NodePools is omitted when the caller can't list nodes or Radar has no node informer.
	NodePools *DashboardNodePools `json:"nodePools,omitempty"`
	// NamespaceRequests is sent only when Node figures are missing for lack of
	// access, the caller's or Radar's own.
	NamespaceRequests *DashboardNamespaceRequests `json:"namespaceRequests,omitempty"`
	Audit             *DashboardAudit             `json:"audit,omitempty"`
	Visibility        *k8s.VisibilitySummary      `json:"visibility,omitempty"`
	// GitOpsControllers summarizes Argo CD / Flux controller pod health.
	// Omitted when no controller was found and every controller namespace
	// was read; sent with status unknown when some couldn't be read.
	GitOpsControllers *DashboardGitOpsControllers `json:"gitopsControllers,omitempty"`
	DeferredLoading   bool                        `json:"deferredLoading,omitempty"`  // True while deferred informers (secrets, events, etc.) are still syncing
	PartialData       []string                    `json:"partialData,omitempty"`      // Resources still loading after the initial wait
	AccessRestricted  bool                        `json:"accessRestricted,omitempty"` // True when user has no namespace access (RBAC)
	// NodesFailed: Radar's Node informer missed its load deadline and is still
	// retrying. Node figures are left out, as while loading, but this is not
	// "still loading", so Node is not in PartialData.
	NodesFailed bool `json:"nodesFailed,omitempty"`
	// NodesUncollected: the caller may list Nodes, but Radar holds none to
	// count (its own identity can't list them), so the gap isn't the caller's.
	NodesUncollected bool `json:"nodesUncollected,omitempty"`
}

// DashboardCRDsResponse is the response for CRD counts (loaded lazily)
type DashboardCRDsResponse struct {
	TopCRDs []DashboardCRDCount `json:"topCRDs"`
}

type DashboardCluster struct {
	// Name is the kubeconfig context, or "in-cluster" in in-cluster mode.
	Name string `json:"name"`
	// KubeconfigCluster is the kubeconfig cluster entry the context points at.
	// Several contexts can share one. Omitted in in-cluster mode.
	KubeconfigCluster string `json:"kubeconfigCluster,omitempty"`
	Platform          string `json:"platform"`
	Version           string `json:"version"`
	Connected         bool   `json:"connected"`
	// UpgradeReviewedThrough is the newest Kubernetes minor the upgrade-impact
	// catalog covers. A static catalog fact, so Home can hint that the cluster
	// is behind without triggering the (expensive) upgrade-readiness scan.
	UpgradeReviewedThrough string `json:"upgradeReviewedThrough,omitempty"`
}

type DashboardHealth struct {
	Healthy       int `json:"healthy"`
	Warning       int `json:"warning"`
	Error         int `json:"error"`
	WarningEvents int `json:"warningEvents"`
}

type DashboardProblem struct {
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	Group           string `json:"group,omitempty"` // API group for CRD disambiguation (e.g., "cluster.x-k8s.io")
	Severity        string `json:"severity"`        // "critical", "high", or "medium"
	Reason          string `json:"reason"`
	Message         string `json:"message"`
	Age             string `json:"age"`
	AgeSeconds      int64  `json:"ageSeconds"`      // For sorting: lower = more recent
	Duration        string `json:"duration"`        // How long the problem has persisted
	DurationSeconds int64  `json:"durationSeconds"` // For sorting by problem age
	OnsetUnknown    bool   `json:"onsetUnknown,omitempty"`
	PodCount        int    `json:"podCount,omitempty"` // For workload rollups: number of affected pods
	// requiredReads are the detection's evidence, checked like an issue's;
	// degraded is what a caller who can't make them sees instead.
	requiredReads []issues.EvidenceRead
	degraded      *issues.DegradedFinding
	expected      bool
}

// mergeResourceCounts adds src's per-namespace counts into dst. Cluster-scoped
// fields (Nodes, Namespaces) are intentionally NOT merged here — those are
// populated separately at the call site after a SAR check. Merging per-
// namespace results would multi-count cluster-scoped values (each iteration
// returns the same cluster-wide number); getDashboardResourceCounts no longer
// populates them at all, so the caller is the only writer.
func mergeResourceCounts(dst *DashboardResourceCounts, src DashboardResourceCounts) {
	dst.Pods.Total += src.Pods.Total
	dst.Pods.Running += src.Pods.Running
	dst.Pods.Pending += src.Pods.Pending
	dst.Pods.Failed += src.Pods.Failed
	dst.Pods.Succeeded += src.Pods.Succeeded
	dst.Deployments.Total += src.Deployments.Total
	dst.Deployments.Available += src.Deployments.Available
	dst.Deployments.Unavailable += src.Deployments.Unavailable
	dst.Deployments.ScaledToZero += src.Deployments.ScaledToZero
	dst.StatefulSets.Total += src.StatefulSets.Total
	dst.StatefulSets.Ready += src.StatefulSets.Ready
	dst.StatefulSets.Unready += src.StatefulSets.Unready
	dst.DaemonSets.Total += src.DaemonSets.Total
	dst.DaemonSets.Ready += src.DaemonSets.Ready
	dst.DaemonSets.Unready += src.DaemonSets.Unready
	dst.Services += src.Services
	dst.Ingresses += src.Ingresses
	dst.Jobs.Total += src.Jobs.Total
	dst.Jobs.Active += src.Jobs.Active
	dst.Jobs.Succeeded += src.Jobs.Succeeded
	dst.Jobs.Failed += src.Jobs.Failed
	dst.CronJobs.Total += src.CronJobs.Total
	dst.CronJobs.Active += src.CronJobs.Active
	dst.CronJobs.Suspended += src.CronJobs.Suspended
	dst.ConfigMaps += src.ConfigMaps
	dst.Secrets += src.Secrets
	dst.PVCs.Total += src.PVCs.Total
	dst.PVCs.Bound += src.PVCs.Bound
	dst.PVCs.Pending += src.PVCs.Pending
	dst.PVCs.Unbound += src.PVCs.Unbound
	dst.Gateways += src.Gateways
	dst.Routes += src.Routes
	// Restricted: union (per-ns may report different missing kinds).
	for _, k := range src.Restricted {
		found := false
		for _, existing := range dst.Restricted {
			if existing == k {
				found = true
				break
			}
		}
		if !found {
			dst.Restricted = append(dst.Restricted, k)
		}
	}
}

type DashboardResourceCounts struct {
	Pods         ResourceCount `json:"pods"`
	Deployments  ResourceCount `json:"deployments"`
	StatefulSets WorkloadCount `json:"statefulSets"`
	DaemonSets   WorkloadCount `json:"daemonSets"`
	Services     int           `json:"services"`
	Ingresses    int           `json:"ingresses"`
	Nodes        NodeCount     `json:"nodes"`
	Namespaces   int           `json:"namespaces"`
	Jobs         JobCount      `json:"jobs"`
	CronJobs     CronJobCount  `json:"cronJobs"`
	ConfigMaps   int           `json:"configMaps"`
	Secrets      int           `json:"secrets"`
	PVCs         PVCCount      `json:"pvcs"`
	Gateways     int           `json:"gateways"`
	Routes       int           `json:"routes"`
	Restricted   []string      `json:"restricted,omitempty"` // Resource kinds the user cannot list
	// PodsPartial: Pods were counted in only part of the scope, because the
	// caller may list them in some namespaces only or Radar doesn't collect
	// them everywhere asked for.
	PodsPartial bool `json:"podsPartial,omitempty"`
	// AccessUnchecked lists kinds ("pods", "secrets") whose permission check
	// failed for some namespace in scope. Those namespaces were not read, but
	// the kind is not called restricted on that alone.
	AccessUnchecked []string `json:"accessUnchecked,omitempty"`
	// PodsFailed: Radar's Pod collection for the readable namespaces missed its
	// load deadline, so the Pod counts are what it holds so far, not the scope's.
	// Sent whether or not the caller can list Nodes.
	PodsFailed bool `json:"podsFailed,omitempty"`
}

type WorkloadCount struct {
	Total   int `json:"total"`
	Ready   int `json:"ready"`
	Unready int `json:"unready"`
}

type DashboardMetrics struct {
	CPU    *MetricSummary `json:"cpu,omitempty"`
	Memory *MetricSummary `json:"memory,omitempty"`
	// UsageAvailable reports whether live usage (UsageMillis/UsagePercent) came
	// from metrics-server. When false, only RequestsMillis/CapacityMillis are
	// meaningful — usage fields are zero.
	UsageAvailable bool `json:"usageAvailable"`
	// UsageUnreportedNodes counts nodes left out of usage because they owed
	// metrics-server no sample and had none (not Ready, or only just joined).
	// Capacity still counts them, so the usage share is then a lower bound.
	UsageUnreportedNodes int `json:"usageUnreportedNodes,omitempty"`
	// UsageMissingNodes counts nodes left out of usage that owed metrics-server
	// a sample and had none. Usage is still the sum of the nodes that reported,
	// and the share against all capacity a lower bound.
	UsageMissingNodes int `json:"usageMissingNodes,omitempty"`
	// RequestsNamespaces names the namespaces whose pods were summed into
	// RequestsMillis/RequestPercent. Omitted when requests cover the whole
	// cluster (matching usage and capacity).
	RequestsNamespaces *resourceapi.NameSet `json:"requestsNamespaces,omitempty"`
	// RequestsUnavailable: no Pod in scope could be read as the caller (denied,
	// or the permission check failed; see resourceCounts), so the request
	// fields are zero because nothing was summed, not because nothing is
	// requested.
	RequestsUnavailable bool `json:"requestsUnavailable,omitempty"`
	// RequestsLoading: Radar's Pods for the scope are still loading, so the
	// request fields are zero rather than a sum of the Pods seen so far.
	RequestsLoading bool `json:"requestsLoading,omitempty"`
	// RequestsFailed: as RequestsLoading, but the load missed its deadline
	// and is still retrying.
	RequestsFailed bool `json:"requestsFailed,omitempty"`
}

type MetricSummary struct {
	UsageMillis    int64 `json:"usageMillis"`
	RequestsMillis int64 `json:"requestsMillis"`
	CapacityMillis int64 `json:"capacityMillis"`
	UsagePercent   int   `json:"usagePercent"`
	RequestPercent int   `json:"requestPercent"`
}

type ResourceCount struct {
	Total       int `json:"total"`
	Running     int `json:"running"`
	Pending     int `json:"pending"`
	Failed      int `json:"failed"`
	Succeeded   int `json:"succeeded"`
	Available   int `json:"available"`
	Unavailable int `json:"unavailable"`
	// ScaledToZero counts Deployments that ask for no replicas.
	ScaledToZero int `json:"scaledToZero,omitempty"`
}

type NodeCount = health.NodeFleetCounts

type JobCount struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

type CronJobCount struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Suspended int `json:"suspended"`
}

type PVCCount struct {
	Total   int `json:"total"`
	Bound   int `json:"bound"`
	Pending int `json:"pending"`
	Unbound int `json:"unbound"`
}

type DashboardCRDCount struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"` // plural resource name (e.g. "rollouts")
	Group string `json:"group"`
	Count int    `json:"count"`
}

type DashboardChange struct {
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	ChangeType string `json:"changeType"`
	Summary    string `json:"summary"`
	Timestamp  string `json:"timestamp"`
}

// DashboardTrafficSummary names the traffic source Radar has detected. Home's
// Live Traffic card draws a fixed picture of the Traffic view and reads only
// this name, so the dashboard does not read flows.
type DashboardTrafficSummary struct {
	Source string `json:"source"`
}

type DashboardHelmSummary struct {
	Total    int                    `json:"total"`
	Releases []DashboardHelmRelease `json:"releases"`
	// Restricted is true when no Helm records could be read and the caller was
	// refused. A refusal in only some namespaces leaves it false and fills
	// UnreadNamespaces instead.
	Restricted bool `json:"restricted,omitempty"`
	// Error + ErrorCode are populated when the Helm read failed for a
	// reason other than RBAC (Helm client not initialized, no resolved
	// rest.Config, network error). Lets the dashboard widget render
	// "Helm unavailable: not configured" instead of an empty list that
	// looks like "this cluster has zero releases." ErrorCode uses the
	// same vocabulary as packages.go ErrCode* (rbac_denied,
	// unreachable, timed_out, unconfigured, auth_required).
	Error     string `json:"error,omitempty"`
	ErrorCode string `json:"errorCode,omitempty"`
	// UnreadNamespaces are namespaces whose Helm records weren't read: the
	// caller was refused there, or the permission check behind that went
	// unanswered. Their releases are missing from Total and Releases; the Helm
	// view may still list them from objects the caller can read. Absent when
	// every namespace in scope was read, and on a restricted or failed answer.
	UnreadNamespaces *resourceapi.NameSet `json:"unreadNamespaces,omitempty"`
}

type DashboardHelmRelease struct {
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	Chart          string `json:"chart"`
	ChartVersion   string `json:"chartVersion"`
	Status         string `json:"status"`
	ResourceHealth string `json:"resourceHealth,omitempty"`
	// See helm.HelmRelease.StatusUnreadCount.
	StatusUnreadCount int `json:"statusUnreadCount,omitempty"`
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	dashStart := time.Now()
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, DashboardResponse{AccessRestricted: true})
		return
	}
	// Decide how to drive the per-namespace helpers:
	//   - namespaces == nil → cluster-admin / no-auth: single call with ""
	//     (cluster-wide informers + cluster-scoped sections).
	//   - non-nil → namespace-restricted user; iterate per ns and aggregate.
	//
	// Cluster-scoped fields (Nodes, total Namespaces, version skew) are gated
	// by SAR for namespace-restricted users — having list-pod cluster-wide is
	// not a license to read those.
	var iterateNamespaces []string
	if namespaces == nil {
		iterateNamespaces = []string{""}
	} else {
		iterateNamespaces = namespaces
	}

	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	resp := DashboardResponse{}
	if result := conn.CachedPermissionResult(); result != nil {
		resp.Visibility = k8s.BuildVisibilitySummary(result, k8s.VisibilityNamespace(namespaces))
	}
	canReadNodes := s.canRead(r, "", "nodes", "", "list")
	canReadNamespaces := s.canRead(r, "", "namespaces", "", "list")

	// Signal to the frontend that some data (events, secrets, configmaps, etc.)
	// may be incomplete because deferred informers are still syncing.
	resp.DeferredLoading = !cache.IsDeferredSynced()

	// If critical informers were promoted at first paint, tell the
	// frontend which kinds are STILL loading (live-filtered, not the
	// snapshot from connect time) so the banner doesn't list kinds that
	// have since populated.
	if pending := cache.PendingPromotedKinds(); len(pending) > 0 {
		resp.PartialData = pending
	}

	// A Node informer still loading holds only the nodes it has seen so far,
	// which would read as the cluster's whole fleet.
	now := time.Now()
	var nodeList []*corev1.Node
	nodesReady, nodesLoading := false, false
	if canReadNodes {
		if nodeLister := cache.Nodes(); nodeLister != nil {
			switch cache.KindReadinessFor(k8score.Nodes) {
			case k8s.KindReady:
				nodeList, _ = nodeLister.List(labels.Everything())
				nodesReady = true
			case k8s.KindFailed:
				// PendingPromotedKinds lists every unsynced promoted kind,
				// failed ones included.
				resp.NodesFailed = true
				resp.PartialData = slices.DeleteFunc(resp.PartialData, func(k string) bool { return k == "Node" })
			default:
				nodesLoading = true
				if !slices.Contains(resp.PartialData, "Node") {
					resp.PartialData = append(resp.PartialData, "Node")
				}
			}
		}
	}
	podNamespaces, podsReadable, podsChecked := s.podReadNamespaces(r, namespaces)

	// --- Slow network calls: run in parallel ---
	var wg sync.WaitGroup
	var cluster DashboardCluster
	var metrics *DashboardMetrics
	var nodeSamples map[string]nodeUsage

	ctx := r.Context()

	wg.Add(2)
	go func() {
		defer wg.Done()
		t := time.Now()
		cluster = s.getDashboardCluster(ctx)
		k8s.LogTiming("  [dashboard] cluster info: %v", time.Since(t))
	}()
	go func() {
		defer wg.Done()
		t := time.Now()
		// Node capacity and usage are cluster-scoped, so omit metrics unless
		// the caller can list Nodes and Radar holds all of them.
		if nodesReady {
			metrics, nodeSamples = s.getDashboardMetrics(ctx, nodeList, podNamespaces, podsReadable, now)
		}
		k8s.LogTiming("  [dashboard] metrics: %v", time.Since(t))
	}()

	// --- Fast cache-based calls: run while network calls are in flight ---
	// Iterate per allowed namespace and aggregate. For cluster-admin / no-auth
	// callers iterateNamespaces is [""], so this collapses to a single
	// cluster-wide call.
	t := time.Now()
	// Problems follow the issues' read rules: a cluster-scoped problem needs
	// list on its kind, and a Secret's own problem and one drawn from Secrets
	// need Secret access.
	canReadClusterScoped := s.issueClusterScopedAccess(r)
	canReadSubject, canReadEvidence := s.issueSubjectAccess(r), s.issueEvidenceAccess(r)
	// Namespace visibility also admits list deployments; pod health and pod
	// counts need list pods.
	// A nil podNamespaces with podsReadable is a cluster-wide read.
	podReadable := func(ns string) bool {
		return podsReadable && (ns == "" || podNamespaces == nil || slices.Contains(podNamespaces, ns))
	}
	for _, ns := range iterateNamespaces {
		h, probs := s.getDashboardHealth(conn, cache, ns, podReadable(ns))
		resp.Health.Healthy += h.Healthy
		resp.Health.Warning += h.Warning
		resp.Health.Error += h.Error
		for _, p := range probs {
			if p.Kind == "Node" && !canReadNodes {
				continue
			}
			// Scheduling, post-bind and missing-reference rows name a Pod and
			// say why it is stuck; a caller who can't list Pods there gets
			// neither the counts nor these.
			if p.Kind == "Pod" && p.Group == "" && !podReadable(p.Namespace) {
				continue
			}
			if p.Namespace == "" && !canReadClusterScoped(p.Kind, p.Group) {
				continue
			}
			if !canReadSubject(issues.Ref{Group: p.Group, Kind: p.Kind, Namespace: p.Namespace, Name: p.Name}) {
				continue
			}
			switch issues.ViewEvidence(p.requiredReads, p.degraded, p.expected, canReadEvidence, false) {
			case issues.EvidenceWithheld, issues.EvidenceExpected:
				continue
			case issues.EvidenceDegraded:
				p.Message = p.degraded.Message
				if !p.degraded.KeepSubjectOnset {
					p.Duration, p.DurationSeconds, p.OnsetUnknown = "", 0, true
				}
			}
			resp.Problems = append(resp.Problems, p)
		}
	}
	k8s.LogTiming("  [dashboard] health: %v", time.Since(t))

	// Secrets, like Pods, need their own list access beyond namespace visibility.
	secretNamespaces, secretsChecked := s.secretReadableNamespacesDecision(r, namespaces)
	secretReadable := func(ns string) bool {
		return secretNamespaces == nil || (ns != "" && slices.Contains(secretNamespaces, ns))
	}

	t = time.Now()
	for _, ns := range iterateNamespaces {
		mergeResourceCounts(&resp.ResourceCounts, s.getDashboardResourceCounts(conn, cache, ns, podReadable(ns), secretReadable(ns)))
	}
	// A failed permission check is not a denial: such a kind is reported
	// unchecked, and restricted only when every check answered.
	markAccess := func(kind string, readable, checked bool) {
		if !checked {
			resp.ResourceCounts.AccessUnchecked = append(resp.ResourceCounts.AccessUnchecked, kind)
		} else if !readable && !slices.Contains(resp.ResourceCounts.Restricted, kind) {
			resp.ResourceCounts.Restricted = append(resp.ResourceCounts.Restricted, kind)
		}
	}
	markAccess("pods", podsReadable, podsChecked)
	markAccess("secrets", secretNamespaces == nil || len(secretNamespaces) > 0, secretsChecked)
	resp.ResourceCounts.PodsPartial = podsReadable && podsPartialRead(cache, namespaces, podNamespaces)
	if podsReadable {
		if a := cache.AssessKindRead(k8score.Pods, podNamespaces); a.Readiness != k8s.KindUnavailable && a.TargetReadiness() == k8s.KindFailed {
			resp.ResourceCounts.PodsFailed = true
		}
	}
	k8s.LogTiming("  [dashboard] resource counts: %v", time.Since(t))

	t = time.Now()
	for _, ns := range iterateNamespaces {
		resp.Health.WarningEvents += s.countWarningEvents(cache, ns)
	}
	k8s.LogTiming("  [dashboard] events: %v", time.Since(t))

	t = time.Now()
	resp.RecentChanges = s.getDashboardRecentChanges(ctx, namespaces)
	k8s.LogTiming("  [dashboard] changes: %v", time.Since(t))

	// Cert health is derived from TLS Secrets — gate by per-user secrets RBAC.
	// Any part of the scope left unread keeps the card, marked partial: with
	// no certificate found, its absence would read as "no certificates".
	// A Radar that never collects Secrets has no card at all.
	// Partial is judged against the namespaces the request named, before they
	// were narrowed to the caller's.
	certNamespaces := secretNamespaces
	// While Secrets load the card is left out rather than sent partial.
	if secretRead := cache.AssessKindRead(k8score.Secrets, certNamespaces); secretRead.Readiness != k8s.KindUnavailable && secretRead.TargetReadiness() != k8s.KindPending {
		requested := parseNamespaces(r.URL.Query())
		certPartial := (namespaces == nil && certNamespaces != nil) ||
			(certNamespaces != nil && slices.ContainsFunc(requested, func(ns string) bool { return !slices.Contains(certNamespaces, ns) })) ||
			len(certNamespaces) < len(namespaces) ||
			!secretRead.Complete
		// The namespaces whose TLS Secrets were read now; nil is all of them.
		readNS := secretRead.Read
		if readNS == nil && secretRead.Readiness != k8s.KindReady {
			readNS = []string{}
		} else if readNS == nil {
			readNS = certNamespaces
		}
		if readNS == nil || len(readNS) > 0 {
			resp.CertificateHealth = s.getDashboardCertificateHealth(cache, readNS)
		}
		if certPartial {
			if resp.CertificateHealth == nil {
				resp.CertificateHealth = &DashboardCertificateHealth{}
			}
			resp.CertificateHealth.Partial = true
			// Where Secrets weren't read, cert-manager's Certificates still
			// say when their certificates expire.
			canList := map[string]bool{}
			canListAll := s.canRead(r, "cert-manager.io", "certificates", "", "list")
			canListCerts := func(ns string) bool {
				if canListAll {
					return true
				}
				ok, seen := canList[ns]
				if !seen {
					ok = s.canRead(r, "cert-manager.io", "certificates", ns, "list")
					canList[ns] = ok
				}
				return ok
			}
			added := addCertManagerHealth(ctx, cache, namespaces, readNS, canListCerts, resp.CertificateHealth, time.Now())
			// A load that failed is retried, not a lasting refusal.
			resp.CertificateHealth.Unread = readNS != nil && len(readNS) == 0 && added == 0 && len(secretRead.Failed) == 0 && secretRead.TargetReadiness() != k8s.KindFailed
		}
	}
	if cache.CustomResourcesPendingWith(conn.DynamicResourceCache()) {
		resp.PartialData = append(resp.PartialData, "custom resources")
	} else {
		resp.NetworkPolicyCoverage = s.getDashboardNetworkPolicyCoverage(r, cache, namespaces)
		if dyn := conn.DynamicResourceCache(); dyn != nil && dyn.FirstSyncPending() {
			resp.PartialData = append(resp.PartialData, "custom resources")
		}
	}
	resp.Audit = s.getDashboardAudit(r, cache, namespaces)
	resp.GitOpsControllers = s.getDashboardGitOpsControllers(r, cache)

	// A zero would read as an empty cluster, so a kind that neither the caller
	// nor Radar's own identity can list is marked restricted. Without auth
	// canRead is always true, yet Radar may have no informer for the kind.
	// A loading Node informer is reported in PartialData and a failed one in
	// NodesFailed, not as restricted.
	if nodesReady {
		resp.ResourceCounts.Nodes = health.CountNodeFleet(nodeList, now)
	} else if !nodesLoading && !resp.NodesFailed {
		resp.ResourceCounts.Restricted = append(resp.ResourceCounts.Restricted, "nodes")
		resp.NodesUncollected = canReadNodes
		if podsReadable {
			resp.NamespaceRequests = s.getDashboardNamespaceRequests(r, cache, namespaces, podNamespaces)
		}
	}
	namespacesCounted := false
	if canReadNamespaces {
		if nsLister := cache.Namespaces(); nsLister != nil {
			nss, _ := nsLister.List(labels.Everything())
			resp.ResourceCounts.Namespaces = len(nss)
			namespacesCounted = true
		}
	}
	if !namespacesCounted {
		// Count the namespaces the caller can see that Radar collects Pods in,
		// whatever the picker narrowed this request to, as the listed count
		// would be. It is a lower bound: the cluster may hold more.
		// KindNamespaces is nil both for cluster-wide Pods and for no Pods at
		// all; only the first may stand in for every namespace.
		collected := cache.KindNamespaces(k8score.Pods)
		if cache.KindReadinessFor(k8score.Pods) == k8s.KindUnavailable {
			collected = []string{}
		}
		if visible := s.getUserNamespaces(r, nil); !readscope.NoNamespaceAccess(visible) {
			resp.ResourceCounts.Namespaces = len(readscope.SelectNamespaces(collected, visible))
		}
		resp.ResourceCounts.Restricted = append(resp.ResourceCounts.Restricted, "namespaces")
	}

	if nodesReady {
		resp.NodeVersionSkew = k8s.DetectVersionSkew(nodeList)
	}

	// --- Wait for network calls and assemble response ---
	wg.Wait()

	if nodesReady {
		// After the metrics read, so the pools split the same samples the
		// cluster's usage was summed from.
		resp.NodePools = summarizeNodePools(nodeList, nodeSamples, now)
	}

	resp.Cluster = cluster
	resp.Metrics = metrics
	// "Available" means live usage is present — not merely that capacity/request
	// data exists. metrics is now non-nil whenever nodes are cached, so gate the
	// flag on actual usage so the frontend's "usage unavailable" hint still fires.
	resp.MetricsServerAvailable = metrics != nil && metrics.UsageAvailable
	resp.TrafficSummary = s.getDashboardTrafficSummary(k8s.BoundOrCurrent(r.Context()))

	k8s.LogTiming(" [dashboard] total: %v", time.Since(dashStart))
	s.writeJSON(w, resp)
}

// handleDashboardHelm returns Helm release summary - loaded lazily to keep main dashboard fast
func (s *Server) handleDashboardHelm(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	namespaces, ok, checked, unread := s.resolveHelmStorageScope(r)
	if !ok {
		s.writeJSON(w, DashboardHelmSummary{})
		return
	}

	summary := s.getDashboardHelmSummary(r, namespaces, checked, unread...)
	s.writeJSON(w, summary)
}

// handleDashboardCRDs returns CRD counts - loaded lazily to keep main dashboard fast.
//
// Cluster-scoped CRDs: each is gated per-kind via SubjectAccessReview, so a
// user with cluster-wide pod visibility (AllowedNamespaces==nil from the
// namespace-discovery probe) doesn't implicitly see cluster-scoped CRDs they
// can't list directly.
//
// Namespaced CRDs: scoped to the user's allowed namespaces. nil = all
// (auth disabled or user has cluster-wide namespaced access). Empty =
// no access.
func (s *Server) handleDashboardCRDs(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) || s.writeIfDiscoveryPending(w, r) {
		return
	}
	namespaces := s.parseNamespacesForUser(r)

	clusterScoped := s.collectClusterScopedCRDCounts(r)
	nsScoped := s.collectNamespacedCRDCounts(r, namespaces)

	s.writeJSON(w, DashboardCRDsResponse{TopCRDs: mergeCRDCounts(clusterScoped, nsScoped)})
}

func (s *Server) getDashboardCluster(ctx context.Context) DashboardCluster {
	info, err := k8s.GetClusterInfo(ctx)
	if err != nil {
		return DashboardCluster{Connected: false}
	}
	return dashboardClusterFromInfo(info)
}

func dashboardClusterFromInfo(info *k8s.ClusterInfo) DashboardCluster {
	return DashboardCluster{
		Name:                   info.DisplayName(),
		KubeconfigCluster:      info.KubeconfigCluster(),
		Platform:               info.Platform,
		Version:                info.KubernetesVersion,
		Connected:              true,
		UpgradeReviewedThrough: upgradereadiness.ReviewedThrough,
	}
}

// getDashboardHealth counts pod health and rolls unhealthy pods up into
// problems only when podsReadable: the caller may list Pods in namespace.
func (s *Server) getDashboardHealth(conn *k8s.Connection, cache *k8s.ResourceCache, namespace string, podsReadable bool) (DashboardHealth, []DashboardProblem) {
	dh := DashboardHealth{}
	problems := make([]DashboardProblem, 0)

	now := time.Now()

	// Pod health
	var pods []*corev1.Pod
	var err error
	if podLister := cache.Pods(); podLister != nil && podsReadable {
		if namespace != "" {
			pods, err = podLister.Pods(namespace).List(labels.Everything())
		} else {
			pods, err = podLister.List(labels.Everything())
		}
	}
	// Pods the post-bind layer owns (stuck ContainerCreating on CNI/volume).
	// Computed up front so the warning rollup below can skip them the same way
	// it skips unschedulable pods — otherwise a long-Pending stuck pod gets
	// both a bare "Pending" rollup row and the richer post-bind row. Keyed
	// "namespace/name"; the slice is reused in the scheduling block below.
	postBind := k8s.DetectPostBindProblems(cache, namespace)
	postBindPods := make(map[string]bool, len(postBind))
	for _, p := range postBind {
		postBindPods[p.Namespace+"/"+p.Name] = true
	}

	// Group unhealthy pods by owner workload for rollup
	ownerGroups := make(map[ownerKey]*ownerGroup)
	var orphanProblems []DashboardProblem

	if err == nil {
		for _, pod := range pods {
			switch health.Pod(pod, now).Level {
			case health.LevelUnhealthy:
				dh.Error++
				collectPodForRollup(pod, "critical", now, ownerGroups, &orphanProblems)
			case health.LevelDegraded:
				dh.Warning++
				// Unschedulable pods (bind-time) and stuck-creating pods
				// (post-bind) are owned by the scheduling rows appended below,
				// which name the actual constraint; don't also roll them up
				// here as a bare "Pending".
				if !health.IsPodUnschedulable(pod) && !postBindPods[pod.Namespace+"/"+pod.Name] {
					collectPodForRollup(pod, "medium", now, ownerGroups, &orphanProblems)
				}
			case health.LevelUnknown:
				// node-lost / unobservable: count as warning so it isn't hidden in
				// the healthy bucket, but don't add a per-pod rollup row — the Node
				// NotReady row is the actionable signal (and the problem detector
				// likewise defers to it), so a per-pod row would just be noise with
				// no real reason to show.
				dh.Warning++
			default: // healthy, neutral
				dh.Healthy++
			}
		}
	}

	// Convert owner groups to rolled-up problems
	for key, g := range ownerGroups {
		// Build reason summary: "CrashLoopBackOff (3), Pending (1)"
		var reasonParts []string
		for reason, count := range g.reasons {
			if count > 1 {
				reasonParts = append(reasonParts, fmt.Sprintf("%s (%d)", reason, count))
			} else {
				reasonParts = append(reasonParts, reason)
			}
		}
		sort.Strings(reasonParts)

		duration := ""
		if !g.onsetUnknown {
			duration = timeutil.FormatAgeShort(g.newestDur)
		}
		problems = append(problems, DashboardProblem{
			Kind:      key.kind,
			Namespace: key.namespace,
			Name:      key.name,
			Severity:  g.severity,
			Reason: fmt.Sprintf("%d %s unhealthy", g.podCount, func() string {
				if g.podCount == 1 {
					return "pod"
				}
				return "pods"
			}()),
			Message:         k8s.Truncate(strings.Join(reasonParts, ", "), 200),
			Age:             timeutil.FormatAgeShort(g.newestAge),
			AgeSeconds:      int64(g.newestAge.Seconds()),
			Duration:        duration,
			DurationSeconds: int64(g.newestDur.Seconds()),
			OnsetUnknown:    g.onsetUnknown,
			PodCount:        g.podCount,
		})
	}
	// Add orphan pod problems (no owner workload)
	problems = append(problems, orphanProblems...)

	// Workload/HPA/CronJob/Node problems (excluding pods, handled above) +
	// direct dangling-ref errors (missing CM/Secret/PVC/SA refs, missing
	// HPA target, missing Ingress backend / TLS / port, missing roleRef,
	// missing StorageClass on a PVC, missing headless Service on a
	// StatefulSet) + webhook-config refs (missing Service on
	// Validating/MutatingWebhookConfiguration). Skip Pod-kind rows from
	// DetectProblems — REST's pod rollup + orphan handling above is the
	// canonical pod surface; including DetectProblems Pod rows would
	// duplicate them. (Missing-ref Pod rows are intentionally kept: those
	// catch pods stuck Pending on missing refs, which the pod-error loop
	// above doesn't surface.)
	detected := append(k8s.DetectProblems(cache, namespace), k8s.DetectMissingRefs(cache, namespace)...)
	detected = append(detected, k8s.DetectMissingWebhookRefs(cache, conn.DynamicResourceCache(), conn.Discovery(), namespace)...)
	// DetectProblems Pod rows duplicate REST's pod rollup above; skip them.
	// DetectMissingRefs Pod rows are kept (different failure category — won't-
	// schedule etc.). We can't tell the source from the Problem struct, so
	// distinguish by whether Reason starts with "Missing " (only emitted by
	// DetectMissingRefs at present). Dedupe keys by (ns, name, reason) so a
	// Pod with multiple distinct missing-ref reasons (e.g. PVC + ConfigMap)
	// keeps a row per blocker — agents triaging a Pending pod need ALL of
	// the missing refs, not just whichever fired first.
	seenPodReason := map[string]bool{}
	for _, p := range detected {
		if p.Kind == "Pod" {
			if !strings.HasPrefix(p.Reason, "Missing ") {
				continue
			}
			key := p.Namespace + "/" + p.Name + "/" + p.Reason
			if seenPodReason[key] {
				continue
			}
			seenPodReason[key] = true
		}
		problems = append(problems, detectionToDashboardProblem(p))
	}

	// Scheduling problems: unschedulable pods (with the offending node
	// constraint named), admission rejections (quota/PodSecurity/webhook — no
	// Pod exists, so the pod rollup above can't see them), and post-bind
	// CNI/volume stalls. Appended directly (not through the Missing-ref Pod
	// filter above) — an Unschedulable row IS the pod's scheduling reason; the
	// pod rollup above skips unschedulable + post-bind pods so they don't
	// double-surface. postBind was computed above for that skip; reuse it.
	sched := k8s.DetectSchedulingProblems(cache, namespace)
	sched = append(sched, k8s.DetectAdmissionProblems(cache, namespace)...)
	sched = append(sched, postBind...)
	for _, p := range sched {
		problems = append(problems, detectionToDashboardProblem(p))
	}

	// CAPI problems (Cluster API resources)
	for _, p := range k8s.DetectCAPIProblems(conn.DynamicResourceCache(), conn.Discovery(), namespace) {
		problems = append(problems, detectionToDashboardProblem(p))
	}

	// Sort: critical first, then high, then medium; within each group sort by age (most recent first)
	// "warning" is below medium — degraded states that aren't immediate
	// failures. Info is inert/posture and ranks last. Unknown severities also
	// rank last instead of falling through to Go's zero value beside critical.
	severityOrder := map[string]int{"critical": 0, "high": 1, "medium": 2, "warning": 3, "info": 4}
	sort.SliceStable(problems, func(i, j int) bool {
		si, ok := severityOrder[problems[i].Severity]
		if !ok {
			si = len(severityOrder)
		}
		sj, ok := severityOrder[problems[j].Severity]
		if !ok {
			sj = len(severityOrder)
		}
		if si != sj {
			return si < sj
		}
		return problems[i].AgeSeconds < problems[j].AgeSeconds
	})

	return dh, problems
}

func detectionToDashboardProblem(p k8s.Detection) DashboardProblem {
	return DashboardProblem{
		Kind:            p.Kind,
		Namespace:       p.Namespace,
		Name:            p.Name,
		Group:           p.Group,
		Severity:        p.Severity,
		Reason:          p.Reason,
		Message:         p.Message,
		Age:             p.Age,
		AgeSeconds:      p.AgeSeconds,
		Duration:        p.Duration,
		DurationSeconds: p.DurationSeconds,
		OnsetUnknown:    p.OnsetUnknown,
		requiredReads:   p.RequiredReads,
		degraded:        p.Degraded,
		expected:        p.ExpectedWhenVerified,
	}
}

func podToProblem(pod *corev1.Pod, severity string, now time.Time) DashboardProblem {
	reason := ""
	message := ""

	// Find the most relevant issue
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			reason = cs.State.Waiting.Reason
			message = cs.State.Waiting.Message
			break
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" {
			reason = cs.State.Terminated.Reason
			message = cs.State.Terminated.Message
			break
		}
		if cs.RestartCount > 3 {
			reason = fmt.Sprintf("RestartCount: %d", cs.RestartCount)
			break
		}
	}

	if reason == "" && pod.Status.Phase == corev1.PodPending {
		reason = "Pending"
		for _, cond := range pod.Status.Conditions {
			if cond.Status == corev1.ConditionFalse && cond.Message != "" {
				message = cond.Message
				break
			}
		}
	}

	if reason == "" && pod.Status.Phase == corev1.PodFailed {
		reason = "Failed"
		if pod.Status.Message != "" {
			message = pod.Status.Message
		}
	}

	if verdict := health.Pod(pod, now); verdict.Reason == "ReadinessGatesNotReady" {
		reason, message = verdict.Reason, verdict.Message
	}
	ageDur := now.Sub(pod.CreationTimestamp.Time)
	durDur, onsetUnknown := podProblemDuration(pod, now)
	duration := ""
	if !onsetUnknown {
		duration = timeutil.FormatAgeShort(durDur)
	}

	return DashboardProblem{
		Kind:            "Pod",
		Namespace:       pod.Namespace,
		Name:            pod.Name,
		Severity:        severity,
		Reason:          reason,
		Message:         k8s.Truncate(message, 200),
		Age:             timeutil.FormatAgeShort(ageDur),
		AgeSeconds:      int64(ageDur.Seconds()),
		Duration:        duration,
		DurationSeconds: int64(durDur.Seconds()),
		OnsetUnknown:    onsetUnknown,
	}
}

// podProblemDuration estimates how long a pod has been in a problematic state.
// Uses condition lastTransitionTime when available, falls back to creation time.
func podProblemDuration(pod *corev1.Pod, now time.Time) (time.Duration, bool) {
	if verdict := health.Pod(pod, now); verdict.Reason == "ReadinessGatesNotReady" {
		since, _ := health.PodReadinessGateFailure(pod, now)
		if since.IsZero() {
			return 0, true
		}
		return now.Sub(since), false
	}
	// For pending pods: use the PodScheduled or Ready condition transition
	// For running-but-unhealthy: use ContainersReady condition transition
	// For failed: use the Ready condition transition
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.ContainersReady && cond.Status == corev1.ConditionFalse {
			if !cond.LastTransitionTime.IsZero() {
				return now.Sub(cond.LastTransitionTime.Time), false
			}
		}
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionFalse {
			if !cond.LastTransitionTime.IsZero() {
				return now.Sub(cond.LastTransitionTime.Time), false
			}
		}
		if cond.Type == corev1.PodScheduled && cond.Status == corev1.ConditionFalse {
			if !cond.LastTransitionTime.IsZero() {
				return now.Sub(cond.LastTransitionTime.Time), false
			}
		}
	}
	// Fallback: use pod creation time
	return now.Sub(pod.CreationTimestamp.Time), false
}

type ownerKey struct{ kind, namespace, name string }
type ownerGroup struct {
	podCount     int
	severity     string
	reasons      map[string]int
	newestDur    time.Duration
	onsetUnknown bool
	newestAge    time.Duration
}

// collectPodForRollup groups a problematic pod under its owner workload, or adds it as an orphan.
func collectPodForRollup(pod *corev1.Pod, severity string, now time.Time, groups map[ownerKey]*ownerGroup, orphans *[]DashboardProblem) {
	// Find the workload owner (Deployment owns ReplicaSet owns Pod, so look for grandparent)
	var ownerKind, ownerName string
	for _, ref := range pod.OwnerReferences {
		if ref.Kind == "ReplicaSet" || ref.Kind == "StatefulSet" || ref.Kind == "DaemonSet" || ref.Kind == "Job" {
			ownerKind = ref.Kind
			ownerName = ref.Name
			break
		}
	}

	// For ReplicaSets, strip the hash suffix to get the Deployment name
	if ownerKind == "ReplicaSet" {
		ownerKind = "Deployment"
		if idx := strings.LastIndex(ownerName, "-"); idx > 0 {
			ownerName = ownerName[:idx]
		}
	}

	// No workload owner — orphan pod
	if ownerKind == "" {
		*orphans = append(*orphans, podToProblem(pod, severity, now))
		return
	}

	key := ownerKey{ownerKind, pod.Namespace, ownerName}
	g, ok := groups[key]
	if !ok {
		g = &ownerGroup{
			reasons:   make(map[string]int),
			newestDur: 1<<62 - 1,
			newestAge: 1<<62 - 1,
		}
		groups[key] = g
	}

	g.podCount++
	// Keep worst severity: critical > high > medium
	order := map[string]int{"critical": 0, "high": 1, "medium": 2, "warning": 3}
	if g.severity == "" || order[severity] < order[g.severity] {
		g.severity = severity
	}

	reason := health.PodProblemReason(pod, now)
	if reason != "" {
		g.reasons[reason]++
	}

	ageDur := now.Sub(pod.CreationTimestamp.Time)
	durDur, onsetUnknown := podProblemDuration(pod, now)
	g.onsetUnknown = g.onsetUnknown || onsetUnknown
	if durDur < g.newestDur {
		g.newestDur = durDur
	}
	if ageDur < g.newestAge {
		g.newestAge = ageDur
	}
}

// getDashboardResourceCounts counts Pods only when podsReadable and Secrets only
// when secretsReadable: the caller may list that kind in namespace. The caller
// marks a kind restricted when it is readable nowhere.
func (s *Server) getDashboardResourceCounts(conn *k8s.Connection, cache *k8s.ResourceCache, namespace string, podsReadable, secretsReadable bool) DashboardResourceCounts {
	counts := DashboardResourceCounts{}
	var restricted []string

	// Pods
	var pods []*corev1.Pod
	podLister := cache.Pods()
	switch {
	case !podsReadable:
	case podLister == nil:
		restricted = append(restricted, "pods")
	case namespace != "":
		pods, _ = podLister.Pods(namespace).List(labels.Everything())
	default:
		pods, _ = podLister.List(labels.Everything())
	}
	counts.Pods.Total = len(pods)
	for _, pod := range pods {
		switch pod.Status.Phase {
		case corev1.PodRunning:
			counts.Pods.Running++
		case corev1.PodPending:
			counts.Pods.Pending++
		case corev1.PodFailed:
			counts.Pods.Failed++
		case corev1.PodSucceeded:
			counts.Pods.Succeeded++
		}
	}

	// Deployments
	if depLister := cache.Deployments(); depLister != nil {
		if namespace != "" {
			deps, _ := depLister.Deployments(namespace).List(labels.Everything())
			counts.Deployments.Total = len(deps)
			for _, d := range deps {
				countDeployment(&counts.Deployments, d)
			}
		} else {
			deps, _ := depLister.List(labels.Everything())
			counts.Deployments.Total = len(deps)
			for _, d := range deps {
				countDeployment(&counts.Deployments, d)
			}
		}
	} else {
		restricted = append(restricted, "deployments")
	}

	// StatefulSets (only those that want replicas)
	if ssLister := cache.StatefulSets(); ssLister != nil {
		if namespace != "" {
			ssets, _ := ssLister.StatefulSets(namespace).List(labels.Everything())
			for _, ss := range ssets {
				countStatefulSet(&counts.StatefulSets, ss)
			}
		} else {
			ssets, _ := ssLister.List(labels.Everything())
			for _, ss := range ssets {
				countStatefulSet(&counts.StatefulSets, ss)
			}
		}
	} else {
		restricted = append(restricted, "statefulsets")
	}

	// DaemonSets (only count those with desired > 0)
	if dsLister := cache.DaemonSets(); dsLister != nil {
		if namespace != "" {
			dsets, _ := dsLister.DaemonSets(namespace).List(labels.Everything())
			for _, ds := range dsets {
				if ds.Status.DesiredNumberScheduled == 0 {
					continue
				}
				counts.DaemonSets.Total++
				if ds.Status.NumberUnavailable == 0 {
					counts.DaemonSets.Ready++
				} else {
					counts.DaemonSets.Unready++
				}
			}
		} else {
			dsets, _ := dsLister.List(labels.Everything())
			for _, ds := range dsets {
				if ds.Status.DesiredNumberScheduled == 0 {
					continue
				}
				counts.DaemonSets.Total++
				if ds.Status.NumberUnavailable == 0 {
					counts.DaemonSets.Ready++
				} else {
					counts.DaemonSets.Unready++
				}
			}
		}
	} else {
		restricted = append(restricted, "daemonsets")
	}

	// Services
	if svcLister := cache.Services(); svcLister != nil {
		if namespace != "" {
			svcs, _ := svcLister.Services(namespace).List(labels.Everything())
			counts.Services = len(svcs)
		} else {
			svcs, _ := svcLister.List(labels.Everything())
			counts.Services = len(svcs)
		}
	} else {
		restricted = append(restricted, "services")
	}

	// Ingresses
	if ingLister := cache.Ingresses(); ingLister != nil {
		if namespace != "" {
			ings, _ := ingLister.Ingresses(namespace).List(labels.Everything())
			counts.Ingresses = len(ings)
		} else {
			ings, _ := ingLister.List(labels.Everything())
			counts.Ingresses = len(ings)
		}
	} else {
		restricted = append(restricted, "ingresses")
	}

	// Gateways and routes (via dynamic cache)
	dynamicCache := conn.DynamicResourceCache()
	resourceDiscovery := conn.Discovery()
	if dynamicCache != nil && resourceDiscovery != nil {
		if gwGVR, ok := resourceDiscovery.GetGVR("Gateway"); ok {
			gateways, err := dynamicCache.List(gwGVR, namespace)
			if err != nil {
				log.Printf("WARNING [dashboard] Failed to count Gateways: %v", err)
				restricted = append(restricted, "gateways")
			} else {
				counts.Gateways = len(gateways)
			}
		}
		routesUncounted := false
		for _, routeKind := range []string{"HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute"} {
			if rGVR, ok := resourceDiscovery.GetGVR(routeKind); ok {
				routes, err := dynamicCache.List(rGVR, namespace)
				if err != nil {
					log.Printf("WARNING [dashboard] Failed to count %s: %v", routeKind, err)
					routesUncounted = true
				} else {
					counts.Routes += len(routes)
				}
			}
		}
		if routesUncounted {
			restricted = append(restricted, "routes")
		}
	}

	// Jobs
	if jobLister := cache.Jobs(); jobLister != nil {
		if namespace != "" {
			jobList, _ := jobLister.Jobs(namespace).List(labels.Everything())
			counts.Jobs.Total = len(jobList)
			for _, j := range jobList {
				if j.Status.Active > 0 {
					counts.Jobs.Active++
				}
				counts.Jobs.Succeeded += int(j.Status.Succeeded)
				counts.Jobs.Failed += int(j.Status.Failed)
			}
		} else {
			jobList, _ := jobLister.List(labels.Everything())
			counts.Jobs.Total = len(jobList)
			for _, j := range jobList {
				if j.Status.Active > 0 {
					counts.Jobs.Active++
				}
				counts.Jobs.Succeeded += int(j.Status.Succeeded)
				counts.Jobs.Failed += int(j.Status.Failed)
			}
		}
	} else {
		restricted = append(restricted, "jobs")
	}

	// CronJobs
	if cjLister := cache.CronJobs(); cjLister != nil {
		if namespace != "" {
			cronJobs, _ := cjLister.CronJobs(namespace).List(labels.Everything())
			counts.CronJobs.Total = len(cronJobs)
			for _, cj := range cronJobs {
				if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
					counts.CronJobs.Suspended++
				} else if len(cj.Status.Active) > 0 {
					counts.CronJobs.Active++
				}
			}
		} else {
			cronJobs, _ := cjLister.List(labels.Everything())
			counts.CronJobs.Total = len(cronJobs)
			for _, cj := range cronJobs {
				if cj.Spec.Suspend != nil && *cj.Spec.Suspend {
					counts.CronJobs.Suspended++
				} else if len(cj.Status.Active) > 0 {
					counts.CronJobs.Active++
				}
			}
		}
	} else {
		restricted = append(restricted, "cronjobs")
	}

	// ConfigMaps
	if cmLister := cache.ConfigMaps(); cmLister != nil {
		if namespace != "" {
			cms, _ := cmLister.ConfigMaps(namespace).List(labels.Everything())
			counts.ConfigMaps = len(cms)
		} else {
			cms, _ := cmLister.List(labels.Everything())
			counts.ConfigMaps = len(cms)
		}
	}

	// Secrets (may be nil if RBAC doesn't allow listing secrets)
	if secretsLister := cache.Secrets(); secretsLister != nil && secretsReadable {
		if namespace != "" {
			secrets, _ := secretsLister.Secrets(namespace).List(labels.Everything())
			counts.Secrets = len(secrets)
		} else {
			secrets, _ := secretsLister.List(labels.Everything())
			counts.Secrets = len(secrets)
		}
	}

	// PVCs
	if pvcLister := cache.PersistentVolumeClaims(); pvcLister != nil {
		if namespace != "" {
			pvcs, _ := pvcLister.PersistentVolumeClaims(namespace).List(labels.Everything())
			counts.PVCs.Total = len(pvcs)
			for _, pvc := range pvcs {
				switch pvc.Status.Phase {
				case corev1.ClaimBound:
					counts.PVCs.Bound++
				case corev1.ClaimPending:
					counts.PVCs.Pending++
				default:
					counts.PVCs.Unbound++
				}
			}
		} else {
			pvcs, _ := pvcLister.List(labels.Everything())
			counts.PVCs.Total = len(pvcs)
			for _, pvc := range pvcs {
				switch pvc.Status.Phase {
				case corev1.ClaimBound:
					counts.PVCs.Bound++
				case corev1.ClaimPending:
					counts.PVCs.Pending++
				default:
					counts.PVCs.Unbound++
				}
			}
		}
	}

	counts.Restricted = restricted
	return counts
}

func (s *Server) getDashboardRecentChanges(ctx context.Context, namespaces []string) []DashboardChange {
	store := timeline.GetStore()
	if store == nil {
		return []DashboardChange{}
	}

	opts := timeline.QueryOptions{
		Namespaces:     namespaces,
		Since:          time.Now().Add(-1 * time.Hour),
		Limit:          5,
		FilterPreset:   "workloads",
		ClusterContext: k8s.TimelineClusterContext(k8s.BoundOrCurrent(ctx).ContextName()),
	}

	events, err := store.Query(ctx, opts)
	if err != nil || len(events) == 0 {
		return []DashboardChange{}
	}
	// Per-kind RBAC: the store namespace-filters, but a workload change the user
	// can see the namespace of but not read the kind of would still surface here.
	events = s.filterTimelineEventsByRBAC(ctx, events)

	result := make([]DashboardChange, 0, len(events))
	for _, e := range events {
		summary := ""
		if e.Diff != nil && e.Diff.Summary != "" {
			summary = e.Diff.Summary
		} else if e.Message != "" {
			summary = k8s.Truncate(e.Message, 100)
		}

		result = append(result, DashboardChange{
			Kind:       e.Kind,
			Namespace:  e.Namespace,
			Name:       e.Name,
			ChangeType: string(e.EventType),
			Summary:    summary,
			Timestamp:  e.Timestamp.Format(time.RFC3339),
		})
	}

	return result
}

func (s *Server) getDashboardTrafficSummary(conn *k8s.Connection) *DashboardTrafficSummary {
	manager := connectionruntime.SetFor(conn).Traffic
	if manager == nil {
		return nil
	}
	sourceName := manager.GetActiveSourceName()
	if sourceName == "" {
		return nil
	}
	return &DashboardTrafficSummary{Source: sourceName}
}

// unread are namespaces the storage scope already left out because the caller
// can't list Secrets there; checked is false when a permission check behind
// that went unanswered.
func (s *Server) getDashboardHelmSummary(r *http.Request, namespaces []string, checked bool, unread ...string) DashboardHelmSummary {
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	helmClient := helm.GetClient(r.Context())
	if helmClient == nil {
		return DashboardHelmSummary{
			Releases:  []DashboardHelmRelease{},
			Error:     "Helm client not initialized",
			ErrorCode: ErrCodeUnconfigured,
		}
	}

	releases, read, denied, err := helmClient.ListReleasesRecordingAccess(r.Context(), namespaces, auth.UserFromContext(r.Context()), s.helmObjectScope(r))
	if (err == nil && len(read) == 0 && len(denied) > 0) || helm.ReleaseReadDeniedForCaller(err) {
		// With a permission check unanswered, the read may have fallen back
		// to a cluster-wide list the caller can't make even though some
		// namespace would allow it, so the refusal doesn't establish that.
		if !checked {
			return DashboardHelmSummary{
				Releases:  []DashboardHelmRelease{},
				Error:     "Couldn't check your access to Helm's records. Try again shortly.",
				ErrorCode: ErrCodeUnreachable,
			}
		}
		return DashboardHelmSummary{Releases: []DashboardHelmRelease{}, Restricted: true}
	}
	if err != nil {
		if !errors.Is(r.Context().Err(), context.Canceled) {
			log.Printf("[dashboard] Failed to list Helm releases: %v", err)
		}
		return DashboardHelmSummary{
			Releases:  []DashboardHelmRelease{},
			Error:     err.Error(),
			ErrorCode: errorCodeForHelm(err.Error(), 0),
		}
	}

	summary := dashboardHelmSummaryFromReleases(releases)
	if missing := helm.UnreadStorageNamespaces(unread, denied); len(missing) > 0 {
		summary.UnreadNamespaces = resourceapi.Names(missing, resourceapi.RESTSetLimit)
	}
	return summary
}

func dashboardHelmSummaryFromReleases(releases []helm.HelmRelease) DashboardHelmSummary {
	result := DashboardHelmSummary{
		Total: len(releases),
	}

	// Sort: failed/pending first, then operation-signaled Helm rollbacks,
	// then unhealthy/degraded owned resources.
	sort.SliceStable(releases, func(i, j int) bool {
		return helm.ReleasePriority(releases[i]) < helm.ReleasePriority(releases[j])
	})

	// Take top 6 releases
	limit := min(len(releases), 6)

	result.Releases = make([]DashboardHelmRelease, 0, limit)
	for _, rel := range releases[:limit] {
		result.Releases = append(result.Releases, DashboardHelmRelease{
			Name:              rel.Name,
			Namespace:         rel.Namespace,
			Chart:             rel.Chart,
			ChartVersion:      rel.ChartVersion,
			Status:            rel.Status,
			ResourceHealth:    rel.ResourceHealth,
			StatusUnreadCount: rel.StatusUnreadCount,
		})
	}

	return result
}

func (s *Server) countWarningEvents(cache *k8s.ResourceCache, namespace string) int {
	if cache.Events() == nil {
		return 0
	}
	count := 0
	_ = cache.ForEachEvent(namespace, func(ev k8score.EventView) bool {
		if ev.Type() == "Warning" {
			count++
		}
		return true
	})
	return count
}

// getDashboardMetrics returns capacity, requests and usage for nodes, plus the
// metrics-server samples usage was summed from so the node pools can share them.
// podNamespaces and podsReadable come from podReadNamespaces.
func (s *Server) getDashboardMetrics(ctx context.Context, nodes []*corev1.Node, podNamespaces []string, podsReadable bool, now time.Time) (*DashboardMetrics, map[string]nodeUsage) {
	// Node capacity and pod requests come from the cache — they don't need
	// metrics-server. Live usage does. Compute the cached values first and
	// treat usage as best-effort so a missing/slow metrics-server still leaves
	// requests vs. capacity on the dashboard.
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil || len(nodes) == 0 {
		return nil, nil
	}

	var pods []*corev1.Pod
	requestsLoading, requestsFailed := false, false
	if podsReadable {
		pods = readscope.ListPodsScoped(cache.Pods(), podNamespaces)
		// Namespaces Radar doesn't collect are not loading: requestsNamespaces
		// already leaves them out.
		if a := cache.AssessKindRead(k8score.Pods, podNamespaces); a.Readiness != k8s.KindUnavailable {
			switch a.TargetReadiness() {
			case k8s.KindPending:
				requestsLoading = true
			case k8s.KindFailed:
				requestsFailed = true
			}
		}
	} else {
		podNamespaces = []string{}
	}
	cr := computeCapacityRequests(nodes, pods)
	if requestsLoading || requestsFailed {
		cr.cpuReqMillis, cr.memReqBytes = 0, 0
	}

	// Live usage from metrics-server — best-effort. Query via raw REST to avoid
	// adding k8s.io/metrics dependency; metrics-server forwards impersonation
	// headers, so a user without metrics.k8s.io/nodes access gets a 403. A
	// missing, forbidden, or slow metrics-server leaves usageAvailable false
	// rather than discarding the capacity/request data computed above.
	samples, _ := s.fetchNodeUsage(ctx)
	usage := sumNodeUsage(nodes, samples, now)
	var cpu, mem *MetricSummary
	if usage.ok {
		cpu, mem = buildMetricSummaries(cr, usage.cpuMillis, usage.memBytes)
	} else {
		cpu, mem = buildMetricSummaries(cr, 0, 0)
	}

	metrics := &DashboardMetrics{
		CPU:                 cpu,
		Memory:              mem,
		UsageAvailable:      usage.ok,
		RequestsUnavailable: !podsReadable,
		RequestsLoading:     requestsLoading,
		RequestsFailed:      requestsFailed,
	}
	if usage.ok {
		metrics.UsageUnreportedNodes = usage.unreported
		metrics.UsageMissingNodes = usage.missing
	}
	if cpu != nil || mem != nil {
		metrics.RequestsNamespaces = requestsScopeNamespaces(cache, podNamespaces)
	}
	return metrics, samples
}

// Helper functions

// collectClusterScopedCRDCounts returns counts of cluster-scoped CRD instances
// the calling user is authorized to see. Each cluster-scoped CRD is gated by
// a per-kind SubjectAccessReview; CRDs the user can't list are omitted.
func (s *Server) collectClusterScopedCRDCounts(r *http.Request) []DashboardCRDCount {
	conn := k8s.BoundOrCurrent(r.Context())
	disc := conn.Discovery()
	dynamicCache := conn.DynamicResourceCache()
	if disc == nil || dynamicCache == nil {
		return nil
	}
	resources, err := disc.GetAPIResources()
	if err != nil {
		return nil
	}

	seen := make(map[string]bool)
	var counts []DashboardCRDCount
	for _, res := range resources {
		if !res.IsCRD || res.Namespaced {
			continue
		}
		key := res.Group + "/" + res.Kind
		if seen[key] {
			continue
		}
		seen[key] = true

		// Per-kind cluster-scoped SAR. canRead caches the result on
		// UserPermissions and short-circuits when auth is disabled.
		if !s.canRead(r, res.Group, res.Name, "", "list") {
			continue
		}
		gvr, ok := disc.GetGVRWithGroup(res.Kind, res.Group)
		if !ok {
			continue
		}
		if !dynamicCache.IsSynced(gvr) {
			continue
		}
		items, err := dynamicCache.List(gvr, "")
		if err != nil {
			log.Printf("WARNING [dashboard] Failed to count cluster-scoped CRD %s.%s: %v", res.Name, res.Group, err)
			continue
		}
		if len(items) > 0 {
			counts = append(counts, DashboardCRDCount{
				Kind:  res.Kind,
				Name:  res.Name,
				Group: res.Group,
				Count: len(items),
			})
		}
	}
	return counts
}

// collectNamespacedCRDCounts returns counts of namespaced CRD instances.
//
// allowed semantics (matches parseNamespacesForUser):
//   - nil:        cluster-wide listing (auth off or cluster-wide namespaced
//     access). One call to dynamicCache.List with namespace="".
//   - empty:      user has no namespace access; returns nil.
//   - non-empty:  iterate per allowed namespace and sum.
//
// Trivy reports count only in namespaces where the caller may list them.
func (s *Server) collectNamespacedCRDCounts(r *http.Request, allowed []string) []DashboardCRDCount {
	if allowed != nil && len(allowed) == 0 {
		return nil
	}
	conn := k8s.BoundOrCurrent(r.Context())
	disc := conn.Discovery()
	dynamicCache := conn.DynamicResourceCache()
	if disc == nil || dynamicCache == nil {
		return nil
	}
	resources, err := disc.GetAPIResources()
	if err != nil {
		return nil
	}

	seen := make(map[string]bool)
	var counts []DashboardCRDCount
	trivyAccess := s.newTrivyCountAccess(r)
	for _, res := range resources {
		if !res.IsCRD || !res.Namespaced {
			continue
		}
		key := res.Group + "/" + res.Kind
		if seen[key] {
			continue
		}
		seen[key] = true

		gvr, ok := disc.GetGVRWithGroup(res.Kind, res.Group)
		if !ok {
			continue
		}
		if !dynamicCache.IsSynced(gvr) {
			continue
		}
		scope := allowed
		if k8s.RequiresExactNamespaceAccess(gvr) {
			readable, all, complete := trivyAccess.scope(gvr, allowed)
			if !complete || (!all && len(readable) == 0) {
				continue
			}
			scope = readable
		}
		total := 0
		if scope == nil {
			// Cluster-wide list across all namespaces.
			items, err := dynamicCache.List(gvr, "")
			if err != nil {
				log.Printf("WARNING [dashboard] Failed to count namespaced CRD %s.%s cluster-wide: %v", k8s.SanitizeForLog(res.Name), k8s.SanitizeForLog(res.Group), err)
				continue
			}
			total = len(items)
		} else {
			for _, ns := range scope {
				items, err := dynamicCache.List(gvr, ns)
				if err != nil {
					log.Printf("WARNING [dashboard] Failed to count namespaced CRD %s.%s in ns=%s: %v", k8s.SanitizeForLog(res.Name), k8s.SanitizeForLog(res.Group), k8s.SanitizeForLog(ns), err)
					continue
				}
				total += len(items)
			}
		}
		if total > 0 {
			counts = append(counts, DashboardCRDCount{
				Kind:  res.Kind,
				Name:  res.Name,
				Group: res.Group,
				Count: total,
			})
		}
	}
	return counts
}

// mergeCRDCounts combines two CRD count lists, sorts by count descending,
// and trims to the top 8 (matching the cluster-wide getDashboardCRDCounts
// behavior).
func mergeCRDCounts(a, b []DashboardCRDCount) []DashboardCRDCount {
	merged := make([]DashboardCRDCount, 0, len(a)+len(b))
	merged = append(merged, a...)
	merged = append(merged, b...)
	sort.Slice(merged, func(i, j int) bool { return merged[i].Count > merged[j].Count })
	if len(merged) > 8 {
		merged = merged[:8]
	}
	return merged
}

// DashboardNetworkPolicyCoverage reports how many workloads are covered by at least one NetworkPolicy.
type DashboardNetworkPolicyCoverage struct {
	TotalPolicies            int `json:"totalPolicies"`
	StagedPolicies           int `json:"stagedPolicies,omitempty"`
	CoveredWorkloads         int `json:"coveredWorkloads"`
	CoveredWorkloadsIfStaged int `json:"coveredWorkloadsIfStaged"`
	TotalWorkloads           int `json:"totalWorkloads"`
	// Workloads left out of TotalWorkloads, so the card can say what it skipped.
	IgnoredNamespaceWorkloads int `json:"ignoredNamespaceWorkloads,omitempty"`
	HostNetworkWorkloads      int `json:"hostNetworkWorkloads,omitempty"`
	// The kinds the counted policies are, so the card can open the one list
	// that holds them all when there is only one.
	PolicyKinds []DashboardPolicyKind `json:"policyKinds,omitempty"`
}

// DashboardPolicyKind is one policy API: its Kubernetes kind and API group.
type DashboardPolicyKind struct {
	Kind  string `json:"kind"`
	Group string `json:"group"`
}

type npSelector struct {
	namespace string
	name      string
	selector  labels.Selector
	// cilium marks a CiliumNetworkPolicy sharing this list with the core
	// networking.k8s.io policies. A staged Calico deletion names a policy in one
	// family or the other, never both.
	cilium bool
}

type dashboardCalicoPolicy struct {
	policy     *unstructured.Unstructured
	matcher    *netpol.CalicoPolicyMatcher
	definition topology.CalicoPolicyKind
	// group is the API group the policy was read from, which a listed item's
	// own apiVersion may leave out.
	group string
	// previewsProtection is false for the staged actions that describe removing
	// or ignoring a policy rather than adding one.
	previewsProtection bool
	// stagesRemoval is true only for a staged deletion. An ignored staged policy
	// previews nothing, but it does not take the enforced policy away either.
	stagesRemoval bool
}

// stagedPolicyTarget identifies the enforced policy a staged one refers to.
// A StagedKubernetesNetworkPolicy stages a change to a policy in
// networking.k8s.io, so the family has to be part of the identity.
type stagedPolicyTarget struct {
	kubernetesFamily bool
	kind             string
	namespace        string
	name             string
}

type dashboardPolicyWorkload struct {
	key            string
	namespace      string
	labels         map[string]string
	serviceAccount string
}

func (s *Server) dashboardPolicyReadScope(r *http.Request, namespaces []string, group, resource string) (clusterWide bool, readable []string) {
	allNamespaces := namespaces == nil || (len(namespaces) == 0 && auth.UserFromContext(r.Context()) == nil)
	if allNamespaces {
		return s.canRead(r, group, resource, "", "list"), nil
	}
	if len(namespaces) == 0 {
		return false, nil
	}
	for _, namespace := range namespaces {
		if s.canRead(r, group, resource, namespace, "list") {
			readable = append(readable, namespace)
		}
	}
	return false, readable
}

// calicoSelectorLabels returns the namespace and service-account labels Calico
// selectors are evaluated against, including the labels Calico adds itself.
func calicoSelectorLabels(cache *k8s.ResourceCache) (namespaceLabels, serviceAccountLabels map[string]map[string]string) {
	namespaceLabels = make(map[string]map[string]string)
	serviceAccountLabels = make(map[string]map[string]string)
	if namespaceLister := cache.Namespaces(); namespaceLister != nil {
		if items, err := namespaceLister.List(labels.Everything()); err == nil {
			for _, namespace := range items {
				itemLabels := make(map[string]string, len(namespace.Labels)+2)
				for key, value := range namespace.Labels {
					itemLabels[key] = value
				}
				itemLabels["kubernetes.io/metadata.name"] = namespace.Name
				itemLabels["projectcalico.org/name"] = namespace.Name
				namespaceLabels[namespace.Name] = itemLabels
			}
		}
	}
	if serviceAccountLister := cache.ServiceAccounts(); serviceAccountLister != nil {
		if items, err := serviceAccountLister.List(labels.Everything()); err == nil {
			for _, account := range items {
				itemLabels := make(map[string]string, len(account.Labels)+2)
				for key, value := range account.Labels {
					itemLabels[key] = value
				}
				itemLabels["projectcalico.org/name"] = account.Name
				itemLabels["kubernetes.io/service-account.name"] = account.Name
				serviceAccountLabels[account.Namespace+"/"+account.Name] = itemLabels
			}
		}
	}
	return namespaceLabels, serviceAccountLabels
}

func (s *Server) getDashboardNetworkPolicyCoverage(r *http.Request, cache *k8s.ResourceCache, namespaces []string) *DashboardNetworkPolicyCoverage {
	npLister := cache.NetworkPolicies()
	allNamespaces := namespaces == nil || (len(namespaces) == 0 && auth.UserFromContext(r.Context()) == nil)

	var allNPs []npSelector
	if npLister != nil {
		clusterWide, readableNamespaces := s.dashboardPolicyReadScope(r, namespaces, "", "networkpolicies")
		if clusterWide {
			nps, err := npLister.List(labels.Everything())
			if err != nil {
				log.Printf("[dashboard] Failed to list NetworkPolicies: %v", err)
				return nil
			}
			for _, np := range nps {
				sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
				if err != nil {
					continue
				}
				allNPs = append(allNPs, npSelector{namespace: np.Namespace, name: np.Name, selector: sel})
			}
		} else {
			for _, ns := range readableNamespaces {
				nps, err := npLister.NetworkPolicies(ns).List(labels.Everything())
				if err != nil {
					log.Printf("[dashboard] Failed to list NetworkPolicies in namespace %s: %v", ns, err)
					continue
				}
				for _, np := range nps {
					sel, err := metav1.LabelSelectorAsSelector(&np.Spec.PodSelector)
					if err != nil {
						continue
					}
					allNPs = append(allNPs, npSelector{namespace: np.Namespace, name: np.Name, selector: sel})
				}
			}
		}
	}

	var calicoPolicies []dashboardCalicoPolicy
	seenCalicoPolicies := make(map[string]struct{})
	conn := k8s.BoundOrCurrent(r.Context())
	if dynamicCache := conn.DynamicResourceCache(); dynamicCache != nil {
		if discovery := conn.Discovery(); discovery != nil {
			if cnpGVR, ok := discovery.GetGVRWithGroup("CiliumNetworkPolicy", "cilium.io"); ok {
				clusterWide, readableNamespaces := s.dashboardPolicyReadScope(r, namespaces, cnpGVR.Group, cnpGVR.Resource)
				var cnps []*unstructured.Unstructured
				var err error
				if clusterWide {
					cnps, err = dynamicCache.List(cnpGVR, "")
				} else if len(readableNamespaces) > 0 {
					cnps, err = dynamicCache.ListNamespaces(cnpGVR, readableNamespaces)
				}
				// An informer that hasn't synced lists nothing; that is unknown
				// coverage, not "no policies".
				if (clusterWide || len(readableNamespaces) > 0) && err == nil && !dynamicCache.IsSynced(cnpGVR) {
					return nil
				}
				if err == nil {
					for _, cnp := range cnps {
						ns := cnp.GetNamespace()
						if !clusterWide && !slices.Contains(readableNamespaces, ns) {
							continue
						}
						selectorMap, _, _ := unstructured.NestedMap(cnp.Object, "spec", "endpointSelector", "matchLabels")
						if len(selectorMap) == 0 {
							allNPs = append(allNPs, npSelector{namespace: ns, name: cnp.GetName(), selector: labels.Everything(), cilium: true})
						} else {
							selectorLabels := make(map[string]string)
							for k, v := range selectorMap {
								if sv, ok := v.(string); ok {
									selectorLabels[k] = sv
								}
							}
							if sel, err := metav1.LabelSelectorAsSelector(&metav1.LabelSelector{MatchLabels: selectorLabels}); err == nil {
								allNPs = append(allNPs, npSelector{namespace: ns, name: cnp.GetName(), selector: sel, cilium: true})
							}
						}
					}
				}
			}

			calicoDefinitions := topology.CalicoPolicyKinds()
			for _, group := range topology.CalicoAPIGroups() {
				for _, definition := range calicoDefinitions {
					gvr, ok := discovery.GetGVRWithGroup(definition.Kind, group)
					if !ok {
						continue
					}
					var policies []*unstructured.Unstructured
					var err error
					read := false
					if definition.Namespaced {
						clusterWide, readableNamespaces := s.dashboardPolicyReadScope(r, namespaces, group, gvr.Resource)
						if clusterWide {
							read = true
							policies, err = dynamicCache.List(gvr, "")
						} else if len(readableNamespaces) > 0 {
							read = true
							policies, err = dynamicCache.ListNamespaces(gvr, readableNamespaces)
						}
					} else {
						if s.canRead(r, group, gvr.Resource, "", "list") {
							read = true
							policies, err = dynamicCache.List(gvr, "")
						}
					}
					if err != nil {
						continue
					}
					if read && !dynamicCache.IsSynced(gvr) {
						return nil
					}
					for _, policy := range policies {
						identity := definition.Kind + "\x00" + policy.GetNamespace() + "\x00" + policy.GetName()
						if _, seen := seenCalicoPolicies[identity]; seen {
							continue
						}
						seenCalicoPolicies[identity] = struct{}{}
						calicoPolicies = append(calicoPolicies, dashboardCalicoPolicy{
							policy:             policy,
							matcher:            netpol.CompileCalicoPolicyMatcher(policy),
							definition:         definition,
							group:              group,
							previewsProtection: !definition.Staged || netpol.CalicoStagedActionPreviewsProtection(policy),
							stagesRemoval:      definition.Staged && netpol.CalicoStagedActionStagesRemoval(policy),
						})
					}
				}
			}
		}
	}

	// Workloads in the audit's ignored namespaces are left out of the total,
	// the same as the audit findings leave them out. So are hostNetwork
	// workloads: their pods use the node's network, and whether a network
	// policy applies there depends on the network plugin.
	ignoredNamespace := bp.IgnoredNamespaceMatcher(getAuditConfig().IgnoredNamespaces)
	workloads := make([]dashboardPolicyWorkload, 0)
	ignoredNamespaceWorkloads, hostNetworkWorkloads := 0, 0
	addWorkload := func(kind, ns, name string, template *corev1.PodTemplateSpec) {
		if ignoredNamespace(ns) {
			ignoredNamespaceWorkloads++
			return
		}
		if template.Spec.HostNetwork {
			hostNetworkWorkloads++
			return
		}
		templateLabels := template.Labels
		serviceAccount := template.Spec.ServiceAccountName
		if serviceAccount == "" {
			serviceAccount = "default"
		}
		workloads = append(workloads, dashboardPolicyWorkload{
			key:            kind + "/" + ns + "/" + name,
			namespace:      ns,
			labels:         templateLabels,
			serviceAccount: serviceAccount,
		})
	}

	if depLister := cache.Deployments(); depLister != nil {
		if allNamespaces {
			deps, _ := depLister.List(labels.Everything())
			for _, d := range deps {
				addWorkload("Deployment", d.Namespace, d.Name, &d.Spec.Template)
			}
		} else {
			for _, ns := range namespaces {
				deps, _ := depLister.Deployments(ns).List(labels.Everything())
				for _, d := range deps {
					addWorkload("Deployment", d.Namespace, d.Name, &d.Spec.Template)
				}
			}
		}
	}

	if stsLister := cache.StatefulSets(); stsLister != nil {
		if allNamespaces {
			stss, _ := stsLister.List(labels.Everything())
			for _, s := range stss {
				addWorkload("StatefulSet", s.Namespace, s.Name, &s.Spec.Template)
			}
		} else {
			for _, ns := range namespaces {
				stss, _ := stsLister.StatefulSets(ns).List(labels.Everything())
				for _, s := range stss {
					addWorkload("StatefulSet", s.Namespace, s.Name, &s.Spec.Template)
				}
			}
		}
	}

	if dsLister := cache.DaemonSets(); dsLister != nil {
		if allNamespaces {
			dss, _ := dsLister.List(labels.Everything())
			for _, d := range dss {
				addWorkload("DaemonSet", d.Namespace, d.Name, &d.Spec.Template)
			}
		} else {
			for _, ns := range namespaces {
				dss, _ := dsLister.DaemonSets(ns).List(labels.Everything())
				for _, d := range dss {
					addWorkload("DaemonSet", d.Namespace, d.Name, &d.Spec.Template)
				}
			}
		}
	}

	covered := make(map[string]bool)
	coveredIfStaged := make(map[string]bool)
	// Both label maps exist only to evaluate Calico's namespace and
	// service-account selectors. On a cluster without Calico policies, building
	// them walks every namespace and every ServiceAccount for nothing, on a
	// request the dashboard makes constantly.
	namespaceLabels := make(map[string]map[string]string)
	serviceAccountLabels := make(map[string]map[string]string)
	if len(calicoPolicies) > 0 {
		namespaceLabels, serviceAccountLabels = calicoSelectorLabels(cache)
	}

	// A staged deletion is a preview of protection going away, so the enforced
	// policy it names must not count towards the projected coverage.
	stagedForDeletion := make(map[stagedPolicyTarget]bool)
	for _, policy := range calicoPolicies {
		if !policy.stagesRemoval || policy.definition.Stages == "" {
			continue
		}
		stagedForDeletion[stagedPolicyTarget{
			kubernetesFamily: policy.definition.Kubernetes,
			kind:             policy.definition.Stages,
			namespace:        policy.policy.GetNamespace(),
			name:             policy.policy.GetName(),
		}] = true
	}

	for _, workload := range workloads {
		for _, np := range allNPs {
			// Both answers are settled once a policy that survives the staged set
			// matches; the rest of the list cannot change either of them.
			if covered[workload.key] && coveredIfStaged[workload.key] {
				break
			}
			if np.namespace != workload.namespace || !np.selector.Matches(labels.Set(workload.labels)) {
				continue
			}
			covered[workload.key] = true
			if np.cilium || !stagedForDeletion[stagedPolicyTarget{kubernetesFamily: true, kind: "NetworkPolicy", namespace: np.namespace, name: np.name}] {
				coveredIfStaged[workload.key] = true
			}
		}
		calicoEndpointLabels := netpol.CalicoEndpointLabels(workload.namespace, workload.labels, workload.serviceAccount)
		for _, policy := range calicoPolicies {
			if policy.definition.Namespaced && policy.policy.GetNamespace() != workload.namespace {
				continue
			}
			policyLabels := calicoEndpointLabels
			if policy.definition.Kubernetes {
				policyLabels = workload.labels
			}
			matched, valid := policy.matcher.Matches(
				policyLabels,
				namespaceLabels[workload.namespace],
				workload.serviceAccount,
				serviceAccountLabels[workload.namespace+"/"+workload.serviceAccount],
			)
			if !valid || !matched {
				continue
			}
			if policy.definition.Staged {
				if policy.previewsProtection {
					coveredIfStaged[workload.key] = true
				}
				continue
			}
			covered[workload.key] = true
			if !stagedForDeletion[stagedPolicyTarget{kind: policy.definition.Kind, namespace: policy.policy.GetNamespace(), name: policy.policy.GetName()}] {
				coveredIfStaged[workload.key] = true
			}
		}
	}

	stagedPolicies := 0
	for _, policy := range calicoPolicies {
		if policy.definition.Staged {
			stagedPolicies++
		}
	}

	return &DashboardNetworkPolicyCoverage{
		PolicyKinds:               dashboardPolicyKinds(allNPs, calicoPolicies),
		TotalPolicies:             len(allNPs) + len(calicoPolicies),
		StagedPolicies:            stagedPolicies,
		CoveredWorkloads:          len(covered),
		CoveredWorkloadsIfStaged:  len(coveredIfStaged),
		TotalWorkloads:            len(workloads),
		IgnoredNamespaceWorkloads: ignoredNamespaceWorkloads,
		HostNetworkWorkloads:      hostNetworkWorkloads,
	}
}

func dashboardPolicyKinds(nps []npSelector, calico []dashboardCalicoPolicy) []DashboardPolicyKind {
	seen := make(map[DashboardPolicyKind]struct{})
	for _, np := range nps {
		if np.cilium {
			seen[DashboardPolicyKind{Kind: "CiliumNetworkPolicy", Group: "cilium.io"}] = struct{}{}
		} else {
			seen[DashboardPolicyKind{Kind: "NetworkPolicy", Group: "networking.k8s.io"}] = struct{}{}
		}
	}
	for _, policy := range calico {
		seen[DashboardPolicyKind{Kind: policy.definition.Kind, Group: policy.group}] = struct{}{}
	}
	kinds := make([]DashboardPolicyKind, 0, len(seen))
	for kind := range seen {
		kinds = append(kinds, kind)
	}
	slices.SortFunc(kinds, func(a, b DashboardPolicyKind) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Kind, b.Kind))
	})
	return kinds
}

// DashboardAudit is the audit summary in the dashboard response.
type DashboardAudit struct {
	MissingInputs []string                            `json:"missingInputs,omitempty"`
	Passing       int                                 `json:"passing"`
	Warning       int                                 `json:"warning"`
	Danger        int                                 `json:"danger"`
	Categories    map[string]DashboardCategorySummary `json:"categories"`
}

// DashboardCategorySummary provides per-category counts for the dashboard.
type DashboardCategorySummary struct {
	Passing int `json:"passing"`
	Warning int `json:"warning"`
	Danger  int `json:"danger"`
}

func (s *Server) getDashboardAudit(r *http.Request, cache *k8s.ResourceCache, namespaces []string) *DashboardAudit {
	results := applyAuditSettings(getCachedResults(cache, namespaces, s.auditOptions(r)), getAuditConfig())
	if results == nil {
		return nil
	}
	cats := make(map[string]DashboardCategorySummary, len(results.Summary.Categories))
	for k, v := range results.Summary.Categories {
		cats[k] = DashboardCategorySummary{
			Passing: v.Passing,
			Warning: v.Warning,
			Danger:  v.Danger,
		}
	}
	return &DashboardAudit{
		MissingInputs: results.MissingInputs,
		Passing:       results.Summary.Passing,
		Warning:       results.Summary.Warning,
		Danger:        results.Summary.Danger,
		Categories:    cats,
	}
}

// countStatefulSet counts a StatefulSet that wants replicas, ready only when
// as many are ready as it wants: a quota can stop it creating the rest.
func countStatefulSet(c *WorkloadCount, ss *appsv1.StatefulSet) {
	desired := int32(1)
	if ss.Spec.Replicas != nil {
		desired = *ss.Spec.Replicas
	}
	if desired == 0 {
		return
	}
	c.Total++
	if ss.Status.ReadyReplicas >= desired {
		c.Ready++
	} else {
		c.Unready++
	}
}

// countDeployment buckets a Deployment against what it asks for, the same
// test the resource list's status uses: one with fewer available replicas than
// it wants is unavailable, even when every Pod it created is up (a quota can
// stop it creating the rest).
func countDeployment(c *ResourceCount, d *appsv1.Deployment) {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	switch {
	case desired == 0:
		c.ScaledToZero++
	case d.Status.AvailableReplicas >= desired:
		c.Available++
	default:
		c.Unavailable++
	}
}
