package opencost

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	localconfig "github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
	"github.com/skyhook-io/radar/pkg/prom"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

type RouteScope struct {
	Capture           func(*http.Request) (*Manager, func() string)
	AllowedNamespaces func(*http.Request, []string) []string
	CanReadNodes      func(*http.Request) bool
}

// RegisterRoutes registers OpenCost routes on the given router.
func RegisterRoutes(r chi.Router, scope RouteScope) {
	r.Get("/opencost/summary", func(w http.ResponseWriter, r *http.Request) { handleSummaryScoped(w, r, scope) })
	r.Get("/opencost/workloads", func(w http.ResponseWriter, r *http.Request) { handleWorkloadsScoped(w, r, scope) })
	r.Get("/opencost/trend", func(w http.ResponseWriter, r *http.Request) { handleTrendScoped(w, r, scope) })
	r.Get("/opencost/nodes", func(w http.ResponseWriter, r *http.Request) { handleNodesScoped(w, r, scope) })
}

func handleSummaryScoped(w http.ResponseWriter, r *http.Request, scope RouteScope) {
	manager, resolveCurrency := scope.Capture(r)
	var allowedNamespaces []string
	if scope.AllowedNamespaces != nil {
		allowedNamespaces = scope.AllowedNamespaces(r, nil)
		if allowedNamespaces != nil && len(allowedNamespaces) == 0 {
			writeJSON(w, http.StatusOK, pkgopencost.CostSummary{Available: false, Reason: pkgopencost.ReasonAccessDenied, Currency: resolvedCurrency(resolveCurrency)})
			return
		}
	}
	connection, err := manager.Selected(r.Context())
	currency := resolvedCurrency(resolveCurrency)
	if err != nil {
		WriteCostResponse(w, manager, pkgopencost.CostSummary{Available: false, Reason: ConnectionFailureReason(err), Currency: currency})
		return
	}
	if connection.Source == SourceKubecost {
		resp, err := pkgopencost.ComputeKubecostSummary(r.Context(), connection.Client, pkgopencost.KubecostCurrentOptions{Currency: currency, ClusterID: connection.ClusterID})
		if err != nil {
			log.Printf("[opencost] Kubecost summary failed: %s", k8s.SanitizeForLog(err.Error()))
			WriteCostResponse(w, manager, pkgopencost.CostSummary{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "kubecost"})
			return
		}
		if allowedNamespaces != nil {
			FilterCostSummary(resp, allowedNamespaces)
		}
		WriteCostResponse(w, manager, resp)
		return
	}
	client, connectionErr := manager.MetricsClient()
	if connectionErr != nil {
		WriteCostResponse(w, manager, pkgopencost.CostSummary{Available: false, Reason: ConnectionFailureReason(connectionErr), Currency: currency, Source: "prometheus"})
		return
	}
	if _, _, err := client.EnsureConnected(r.Context()); err != nil {
		log.Printf("[opencost] EnsureConnected failed (summary): %v", err)
		WriteCostResponse(w, manager, pkgopencost.CostSummary{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "prometheus"})
		return
	}
	resp := NewPromCost(client).Summary(r.Context(), pkgopencost.SummaryOptions{Currency: currency, SkipNodeCost: allowedNamespaces != nil})
	resp.Source = "prometheus"
	if allowedNamespaces != nil {
		FilterCostSummary(resp, allowedNamespaces)
	}
	WriteCostResponse(w, manager, resp)
}

const ConnectionClosedMessage = "Cost connection closed. Retry the request"

func WriteCostResponse(w http.ResponseWriter, manager *Manager, response any) {
	if manager.Closed() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ConnectionClosedMessage})
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[opencost] Failed to encode JSON response: %v", err)
	}
}

func handleWorkloadsScoped(w http.ResponseWriter, r *http.Request, scope RouteScope) {
	manager, resolveCurrency := scope.Capture(r)
	ns := r.URL.Query().Get("namespace")
	if ns == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "namespace parameter is required"})
		return
	}
	if scope.AllowedNamespaces != nil && len(scope.AllowedNamespaces(r, []string{ns})) == 0 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "no access to namespace " + ns})
		return
	}
	connection, err := manager.Selected(r.Context())
	currency := resolvedCurrency(resolveCurrency)
	if err != nil {
		WriteCostResponse(w, manager, pkgopencost.WorkloadCostResponse{Namespace: ns, Reason: ConnectionFailureReason(err), Currency: currency})
		return
	}
	if connection.Source == SourceKubecost {
		resp, err := pkgopencost.ComputeKubecostWorkloads(r.Context(), connection.Client, ns, pkgopencost.KubecostCurrentOptions{Currency: currency, ClusterID: connection.ClusterID, Owners: manager.BuildPodOwnerLookup(ns)})
		if err != nil {
			log.Printf("[opencost] Kubecost workloads failed for namespace %q: %s", k8s.SanitizeForLog(ns), k8s.SanitizeForLog(err.Error()))
			WriteCostResponse(w, manager, pkgopencost.WorkloadCostResponse{Namespace: ns, Reason: ConnectionFailureReason(err), Currency: currency, Source: "kubecost"})
			return
		}
		WriteCostResponse(w, manager, resp)
		return
	}

	client, connectionErr := manager.MetricsClient()
	if connectionErr != nil {
		WriteCostResponse(w, manager, pkgopencost.WorkloadCostResponse{Namespace: ns, Reason: ConnectionFailureReason(connectionErr), Currency: currency, Source: "prometheus"})
		return
	}
	if _, _, err := client.EnsureConnected(r.Context()); err != nil {
		log.Printf("[opencost] EnsureConnected failed (workloads): %v", err)
		WriteCostResponse(w, manager, pkgopencost.WorkloadCostResponse{Namespace: ns, Reason: ConnectionFailureReason(err), Currency: currency, Source: "prometheus"})
		return
	}

	resp := NewPromCost(client).Workloads(r.Context(), ns, manager.BuildPodOwnerLookup(ns))
	resp.Currency = currency
	resp.Source = "prometheus"
	WriteCostResponse(w, manager, resp)
}

// BuildPodOwnerLookup snapshots radar's pod informer for `ns` so
// pkg/opencost.ComputeWorkloadsFromProm can resolve pod→workload without
// depending on client-go.
func (manager *Manager) BuildPodOwnerLookup(ns string) pkgopencost.PodOwnerLookup {
	rc := manager.cache
	if rc == nil || rc.Pods() == nil {
		return nil
	}
	pods, err := rc.Pods().Pods(ns).List(labels.Everything())
	if err != nil {
		return nil
	}
	owners := make(map[string]pkgopencost.WorkloadOwner, len(pods))
	for _, p := range pods {
		owners[p.Name] = resolvePodOwner(p.OwnerReferences)
	}
	return func(podName string) (pkgopencost.WorkloadOwner, bool) {
		o, ok := owners[podName]
		return o, ok
	}
}

// resolvePodOwner walks owner references to find the top-level workload.
// Pods owned by a ReplicaSet are mapped back to the parent Deployment by
// stripping the RS hash suffix.
func resolvePodOwner(refs []metav1.OwnerReference) pkgopencost.WorkloadOwner {
	if len(refs) == 0 {
		return pkgopencost.WorkloadOwner{Kind: "standalone"}
	}
	owner := refs[0]
	if owner.Kind == "ReplicaSet" {
		if deployName := stripReplicaSetSuffix(owner.Name); deployName != owner.Name {
			return pkgopencost.WorkloadOwner{Name: deployName, Kind: "Deployment"}
		}
	}
	return pkgopencost.WorkloadOwner{Name: owner.Name, Kind: owner.Kind}
}

func stripReplicaSetSuffix(name string) string {
	if idx := strings.LastIndex(name, "-"); idx > 0 {
		return name[:idx]
	}
	return name
}

func handleTrendScoped(w http.ResponseWriter, r *http.Request, scope RouteScope) {
	manager, resolveCurrency := scope.Capture(r)
	var namespaces []string
	if scope.AllowedNamespaces != nil {
		namespaces = scope.AllowedNamespaces(r, nil)
		if namespaces != nil && len(namespaces) == 0 {
			writeJSON(w, http.StatusOK, pkgopencost.CostTrendResponse{
				Available: false,
				Reason:    pkgopencost.ReasonAccessDenied,
				Currency:  resolvedCurrency(resolveCurrency),
				Range:     r.URL.Query().Get("range"),
			})
			return
		}
	}
	connection, err := manager.Selected(r.Context())
	currency := resolvedCurrency(resolveCurrency)
	if err != nil {
		WriteCostResponse(w, manager, pkgopencost.CostTrendResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Range: r.URL.Query().Get("range")})
		return
	}
	if connection.Source == SourceKubecost {
		resp, err := pkgopencost.ComputeKubecostTrend(r.Context(), connection.Client, pkgopencost.KubecostTrendOptions{
			Range:      r.URL.Query().Get("range"),
			Namespaces: namespaces,
			Currency:   currency,
			ClusterID:  connection.ClusterID,
		})
		if err != nil {
			log.Printf("[opencost] Kubecost trend failed: %s", k8s.SanitizeForLog(err.Error()))
			WriteCostResponse(w, manager, pkgopencost.CostTrendResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "kubecost", Range: r.URL.Query().Get("range")})
			return
		}
		WriteCostResponse(w, manager, resp)
		return
	}
	client, connectionErr := manager.MetricsClient()
	if connectionErr != nil {
		WriteCostResponse(w, manager, pkgopencost.CostTrendResponse{Available: false, Reason: ConnectionFailureReason(connectionErr), Currency: currency, Source: "prometheus", Range: r.URL.Query().Get("range")})
		return
	}
	if _, _, err := client.EnsureConnected(r.Context()); err != nil {
		log.Printf("[opencost] EnsureConnected failed (trend): %v", err)
		WriteCostResponse(w, manager, pkgopencost.CostTrendResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "prometheus", Range: r.URL.Query().Get("range")})
		return
	}
	resp := NewPromCost(client).Trend(r.Context(), pkgopencost.TrendPromOptions{
		Range:      r.URL.Query().Get("range"),
		Namespaces: namespaces,
	})
	resp.Currency = currency
	resp.Source = "prometheus"
	WriteCostResponse(w, manager, resp)
}

func handleNodesScoped(w http.ResponseWriter, r *http.Request, scope RouteScope) {
	manager, resolveCurrency := scope.Capture(r)
	if scope.CanReadNodes != nil && !scope.CanReadNodes(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "no access to nodes"})
		return
	}
	connection, err := manager.Selected(r.Context())
	currency := resolvedCurrency(resolveCurrency)
	if err != nil {
		WriteCostResponse(w, manager, pkgopencost.NodeCostResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency})
		return
	}
	if connection.Source == SourceKubecost {
		resp, err := pkgopencost.ComputeKubecostNodes(r.Context(), connection.Client, pkgopencost.KubecostCurrentOptions{Currency: currency, ClusterID: connection.ClusterID})
		if err != nil {
			log.Printf("[opencost] Kubecost nodes failed: %s", k8s.SanitizeForLog(err.Error()))
			WriteCostResponse(w, manager, pkgopencost.NodeCostResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "kubecost"})
			return
		}
		manager.attachNodeProviderIDs(resp)
		WriteCostResponse(w, manager, resp)
		return
	}
	client, connectionErr := manager.MetricsClient()
	if connectionErr != nil {
		WriteCostResponse(w, manager, pkgopencost.NodeCostResponse{Available: false, Reason: ConnectionFailureReason(connectionErr), Currency: currency, Source: "prometheus"})
		return
	}
	if _, _, err := client.EnsureConnected(r.Context()); err != nil {
		log.Printf("[opencost] EnsureConnected failed (nodes): %v", err)
		WriteCostResponse(w, manager, pkgopencost.NodeCostResponse{Available: false, Reason: ConnectionFailureReason(err), Currency: currency, Source: "prometheus"})
		return
	}
	resp := NewPromCost(client).Nodes(r.Context())
	resp.Currency = currency
	resp.Source = "prometheus"
	manager.attachNodeProviderIDs(resp)
	WriteCostResponse(w, manager, resp)
}

func FilterCostSummary(resp *pkgopencost.CostSummary, allowed []string) {
	allow := make(map[string]struct{}, len(allowed))
	for _, namespace := range allowed {
		allow[namespace] = struct{}{}
	}
	sourceAvailable := resp.Available
	resp.NamespaceScope = nil
	if sourceAvailable {
		resp.NamespaceScope = make([]string, 0, len(allow))
		for namespace := range allow {
			resp.NamespaceScope = append(resp.NamespaceScope, namespace)
		}
		sort.Strings(resp.NamespaceScope)
	}
	filtered := make([]pkgopencost.NamespaceCost, 0, len(resp.Namespaces))
	resp.TotalHourlyCost = 0
	resp.TotalNetworkCost = 0
	resp.TotalIdleCost = 0
	// Unrequested node capacity cannot be attributed to a namespace, so a
	// scoped summary has no unallocated figure, and its total is the rows'.
	resp.TotalUnallocatedCost = nil
	resp.TotalNodeCost = nil
	resp.TotalUnusedRequestCost = 0
	resp.HourlyCostBasis = pkgopencost.HourlyCostBasisAllocated
	var allocated, usage, storage float64
	storageMeasured := true
	for _, row := range resp.Namespaces {
		if _, ok := allow[row.Name]; !ok {
			continue
		}
		filtered = append(filtered, row)
		resp.TotalHourlyCost += row.HourlyCost
		if row.StorageCost == nil {
			storageMeasured = false
		} else {
			storage += *row.StorageCost
		}
		resp.TotalNetworkCost += row.NetworkCost
		resp.TotalIdleCost += row.IdleCost
		resp.TotalUnusedRequestCost += row.IdleCost
		if !row.UsageUnavailable {
			allocated += row.CPUCost + row.MemoryCost
			usage += row.CPUUsageCost + row.MemoryUsageCost
		}
	}
	resp.Namespaces = filtered
	resp.TotalStorageCost = nil
	if storageMeasured {
		resp.TotalStorageCost = &storage
	}
	resp.TotalAllocatedCost = resp.TotalHourlyCost
	if sourceAvailable && len(filtered) == 0 {
		resp.Available = false
		resp.Reason = pkgopencost.ReasonNoMetrics
	}
	resp.ClusterEfficiency = pkgopencost.EfficiencyPercent(usage, allocated)
	sort.Slice(resp.Namespaces, func(i, j int) bool { return resp.Namespaces[i].HourlyCost > resp.Namespaces[j].HourlyCost })
}

func resolvedCurrency(resolve func() string) string {
	if resolve == nil {
		return pkgopencost.DefaultCurrency
	}
	if currency := resolve(); currency != "" {
		return currency
	}
	return pkgopencost.DefaultCurrency
}

func ConnectionFailureReason(err error) string {
	// First: a Prometheus error carrying this is also IsUnreachable, and the
	// remedy is a URL for the integration that needed the forward.
	if errors.Is(err, portforward.ErrAutoDisabled) {
		if errors.Is(err, ErrKubecostUnavailable) {
			return pkgopencost.ReasonKubecostPortForwardDisabled
		}
		return pkgopencost.ReasonMetricsPortForwardDisabled
	}
	if prometheuspkg.IsUnreachable(err) {
		return pkgopencost.ReasonQueryError
	}
	if errors.Is(err, ErrNoCostSource) {
		return pkgopencost.ReasonNoCostSource
	}
	if errors.Is(err, prometheuspkg.ErrPrometheusNotFound) || errors.Is(err, prometheuspkg.ErrPrometheusUnavailable) || errors.Is(err, k8s.ErrContextConfigurationBusy) {
		return pkgopencost.ReasonNoPrometheus
	}
	if errors.Is(err, ErrKubecostNoData) {
		return pkgopencost.ReasonNoMetrics
	}
	if errors.Is(err, ErrKubecostAuthentication) {
		return pkgopencost.ReasonAuthentication
	}
	if errors.Is(err, ErrKubecostContextMismatch) {
		return pkgopencost.ReasonConfigMismatch
	}
	if errors.Is(err, pkgopencost.ErrKubecostClusterMismatch) {
		return pkgopencost.ReasonConfigMismatch
	}
	if errors.Is(err, pkgopencost.ErrKubecostMalformedResponse) {
		return pkgopencost.ReasonQueryError
	}
	if errors.Is(err, ErrCostSourceEnvConfig) {
		return pkgopencost.ReasonDeploymentConfig
	}
	var settingsErr *connections.SettingsError
	if errors.As(err, &settingsErr) {
		switch {
		case settingsErr.Launch:
			return pkgopencost.ReasonDeploymentConfig
		case settingsErr.Kind == localconfig.IntegrationMetrics:
			return pkgopencost.ReasonMetricsSettings
		default:
			return pkgopencost.ReasonCostSettings
		}
	}
	if errors.Is(err, pkgopencost.ErrAPIKeyRequiresURL) {
		return pkgopencost.ReasonCostSettings
	}
	var httpErr *prom.HTTPError
	if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusUnauthorized || httpErr.StatusCode == http.StatusForbidden) {
		return pkgopencost.ReasonAuthentication
	}
	if errors.Is(err, pkgopencost.ErrKubecostTrendQuery) {
		return pkgopencost.ReasonQueryError
	}
	message := strings.ToLower(err.Error())
	if errors.Is(err, ErrKubecostClusterID) || errors.Is(err, ErrKubecostUnavailable) || strings.Contains(message, "kubecost") {
		return pkgopencost.ReasonSourceUnavailable
	}
	return pkgopencost.ReasonQueryError
}

func (manager *Manager) attachNodeProviderIDs(resp *pkgopencost.NodeCostResponse) {
	if resp == nil || !resp.Available || len(resp.Nodes) == 0 {
		return
	}
	rc := manager.cache
	if rc == nil || rc.Nodes() == nil {
		return
	}
	nodes, err := rc.Nodes().List(labels.Everything())
	if err != nil || len(nodes) == 0 {
		return
	}
	providerIDs := make(map[string]string, len(nodes))
	for _, node := range nodes {
		if node.Spec.ProviderID != "" {
			providerIDs[node.Name] = node.Spec.ProviderID
		}
	}
	for i := range resp.Nodes {
		if providerID, ok := providerIDs[resp.Nodes[i].Name]; ok {
			resp.Nodes[i].ProviderID = providerID
		}
	}
}
