package context

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/csr"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/kagent"
	"github.com/skyhook-io/radar/pkg/karpenter"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rook"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// summarizeUnstructured produces a Summary for CRDs and dynamic resources.
// Uses known CRD extractors where available, falls back to generic extraction.
func summarizeUnstructured(obj *unstructured.Unstructured) *ResourceSummary {
	if obj == nil {
		return &ResourceSummary{Kind: "Unknown"}
	}
	pause := resourcecontext.CrossplanePauseFor(obj)
	s := summarizeUnstructuredKind(obj, pause)
	applyLifecycleFields(s, obj)
	s.CrossplanePause = pause
	return s
}

func summarizeUnstructuredKind(obj *unstructured.Unstructured, pause resourcecontext.CrossplanePauseState) *ResourceSummary {
	gvk := obj.GroupVersionKind()
	kind := gvk.Kind
	group := gvk.Group
	version := gvk.Version

	// Known CRD extractors
	switch {
	case group == "apiextensions.k8s.io" && kind == "CustomResourceDefinition":
		return summarizeCustomResourceDefinition(obj)
	case group == "opentelemetry.io" && kind == "OpenTelemetryCollector":
		return summarizeOpenTelemetryCollector(obj)
	case group == "opentelemetry.io" && kind == "Instrumentation":
		return summarizeOpenTelemetryInstrumentation(obj)
	case group == "flagger.app" && kind == "Canary":
		return summarizeFlaggerCanary(obj)
	case group == "flagger.app" && kind == "MetricTemplate":
		return summarizeFlaggerMetricTemplate(obj)
	case group == TrivyGroup && obj.Object["report"] != nil:
		return summarizeTrivyReport(obj)
	case isPolicyReportKind(group, kind):
		return summarizePolicyReport(obj)
	case group == "argoproj.io" && kind == "Application":
		return summarizeArgoApp(obj)
	case group == "argoproj.io" && kind == "Rollout":
		return summarizeArgoRollout(obj)
	case group == "argoproj.io" && kind == "AnalysisRun":
		return summarizeArgoAnalysisRun(obj)
	case group == "kustomize.toolkit.fluxcd.io" && kind == "Kustomization":
		return summarizeFluxKustomization(obj)
	case group == "helm.toolkit.fluxcd.io" && kind == "HelmRelease":
		return summarizeFluxHelmRelease(obj)
	case group == "gateway.networking.k8s.io" && kind == "Gateway":
		return summarizeGateway(obj)
	case group == "karpenter.sh" && kind == "NodePool":
		return summarizeKarpenterNodePool(obj)
	case group == "karpenter.sh" && kind == "NodeClaim":
		return summarizeKarpenterNodeClaim(obj)
	case karpenter.IsNodeClassKind(group, kind):
		return summarizeKarpenterNodeClass(obj)
	case group == "keda.sh" && kind == "ScaledObject":
		return summarizeKedaScaledObject(obj)
	case group == "keda.sh" && kind == "ScaledJob":
		return summarizeKedaScaledJob(obj)
	case group == "keda.sh" && kind == "TriggerAuthentication":
		return summarizeKedaTriggerAuthentication(obj)
	case group == "keda.sh" && kind == "ClusterTriggerAuthentication":
		return summarizeKedaTriggerAuthentication(obj)
	case group == "gateway.networking.k8s.io" && kind == "GatewayClass":
		return summarizeGatewayClass(obj)
	case group == "gateway.networking.k8s.io" && (kind == "HTTPRoute" || kind == "GRPCRoute" || kind == "TCPRoute" || kind == "TLSRoute" || kind == "UDPRoute"):
		return summarizeGatewayRoute(obj)
	case group == "projectcontour.io" && kind == "HTTPProxy":
		return summarizeContourHTTPProxy(obj)
	case group == "cluster.x-k8s.io" && kind == "Cluster":
		return summarizeCAPICluster(obj)
	case group == "cluster.x-k8s.io" && kind == "Machine":
		return summarizeCAPIMachine(obj)
	case group == "cluster.x-k8s.io" && kind == "MachineDeployment":
		return summarizeCAPIMachineDeployment(obj)
	case group == "cluster.x-k8s.io" && kind == "MachineSet":
		return summarizeCAPIMachineSet(obj)
	case group == "cluster.x-k8s.io" && kind == "MachinePool":
		return summarizeCAPIMachinePool(obj)
	case group == "cluster.x-k8s.io" && kind == "ClusterClass":
		return summarizeCAPIClusterClass(obj)
	case group == "cluster.x-k8s.io" && kind == "MachineHealthCheck":
		return summarizeCAPIMachineHealthCheck(obj)
	case group == "controlplane.cluster.x-k8s.io" && kind == "KubeadmControlPlane":
		return summarizeCAPIKubeadmControlPlane(obj)
	case group == "resource.k8s.io" && kind == "ResourceClaim":
		return summarizeResourceClaim(obj)
	case group == "resource.k8s.io" && kind == "ResourceClaimTemplate":
		return summarizeResourceClaimTemplate(obj)
	case group == "resource.k8s.io" && kind == "DeviceClass":
		return summarizeDeviceClass(obj)
	case group == "resource.k8s.io" && kind == "ResourceSlice":
		return summarizeResourceSlice(obj)
	case group == "nvidia.com" && kind == "ClusterPolicy":
		return summarizeNvidiaClusterPolicy(obj)
	case group == "nvidia.com" && kind == "NVIDIADriver":
		return summarizeNvidiaDriver(obj)
	case group == "nvidia.com" && (version == "v1beta1" || version == "v1alpha1") && kind == "DynamoGraphDeployment":
		return summarizeDynamoGraphDeployment(obj)
	case group == "nvidia.com" && (version == "v1beta1" || version == "v1alpha1") && kind == "DynamoComponentDeployment":
		return summarizeDynamoComponentDeployment(obj)
	case group == agentgatewayGroup && version == "v1alpha1" && kind == "AgentgatewayBackend":
		return summarizeAgentgatewayBackend(obj)
	case group == agentgatewayGroup && version == "v1alpha1" && kind == "AgentgatewayPolicy":
		return summarizeAgentgatewayPolicy(obj)
	case group == kubeAIGroup && version == "v1" && kind == "Model":
		return summarizeKubeAIModel(obj)
	case group == csr.Group && kind == csr.Kind:
		return summarizeCertificateSigningRequest(obj)
	case group == volumeSnapshotGroup && kind == "VolumeSnapshot":
		return summarizeVolumeSnapshot(obj)
	case group == volumeSnapshotGroup && kind == "VolumeSnapshotContent":
		return summarizeVolumeSnapshotContent(obj)
	case group == volumeSnapshotGroup && kind == "VolumeSnapshotClass":
		return summarizeVolumeSnapshotClass(obj)
	case group == metalLBGroup && kind == "IPAddressPool":
		return summarizeMetalLBIPAddressPool(obj)
	case group == metalLBGroup && kind == "L2Advertisement":
		return summarizeMetalLBAdvertisement(obj, "L2")
	case group == metalLBGroup && kind == "BGPAdvertisement":
		return summarizeMetalLBAdvertisement(obj, "BGP")
	case group == metalLBGroup && kind == "BGPPeer":
		return summarizeMetalLBBGPPeer(obj)
	case group == metalLBGroup && kind == "ConfigurationState":
		return summarizeMetalLBConfigurationState(obj)
	case group == rook.Group && kind == "CephCluster":
		return summarizeCephCluster(obj)
	case group == rook.Group && kind == "CephBlockPool":
		return summarizeCephBlockPool(obj)
	case group == kagent.Group && kagent.ReportsStatus(kind):
		return summarizeKagent(obj)
	case group == kaiSchedulingGroup && kind == "Queue":
		return summarizeKaiQueue(obj)
	case group == kaiSchedulingGroup && kind == "PodGroup":
		return summarizeKaiPodGroup(obj)
	case isInferencePoolGroup(group) && kind == "InferencePool":
		return summarizeInferencePool(obj)
	case isInferenceObjectiveGroup(group) && kind == "InferenceObjective":
		return summarizeInferenceObjective(obj)
	case group == leaderWorkerSetGroup && kind == "LeaderWorkerSet":
		return summarizeLeaderWorkerSet(obj)
	}

	// Generic fallback
	return summarizeGenericCRD(obj, pause)
}

// draRequestDeviceClasses collects deviceClassName values across all API
// shapes: v1/v1beta2 nest under "exactly" or "firstAvailable" subrequests;
// v1beta1 had deviceClassName directly on the request.
func draRequestDeviceClasses(obj *unstructured.Unstructured, path ...string) []string {
	var classes []string
	seen := map[string]bool{}
	add := func(dc string) {
		if dc != "" && !seen[dc] {
			seen[dc] = true
			classes = append(classes, dc)
		}
	}
	requests, _, _ := unstructured.NestedSlice(obj.Object, path...)
	for _, r := range requests {
		req, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if dc, _, _ := unstructured.NestedString(req, "exactly", "deviceClassName"); dc != "" {
			add(dc)
		} else if dc, _, _ := unstructured.NestedString(req, "deviceClassName"); dc != "" {
			add(dc)
		}
		subs, _, _ := unstructured.NestedSlice(req, "firstAvailable")
		for _, s := range subs {
			if sub, ok := s.(map[string]any); ok {
				if dc, _, _ := unstructured.NestedString(sub, "deviceClassName"); dc != "" {
					add(dc)
				}
			}
		}
	}
	return classes
}

func summarizeResourceClaim(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "ResourceClaim",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}
	if classes := draRequestDeviceClasses(obj, "spec", "devices", "requests"); len(classes) > 0 {
		s.Type = strings.Join(classes, ", ")
	}
	// Allocated is keyed to devices.results — an allocation block without
	// assigned devices must not read as allocated.
	results, _, _ := unstructured.NestedSlice(obj.Object, "status", "allocation", "devices", "results")
	reserved, _, _ := unstructured.NestedSlice(obj.Object, "status", "reservedFor")
	switch {
	case len(results) > 0 && len(reserved) > 0:
		s.Status = "Allocated"
		s.Ready = fmt.Sprintf("reserved by %d consumer(s)", len(reserved))
	case len(results) > 0:
		s.Status = "Allocated"
		s.Issue = "allocated but not reserved by any consumer"
	default:
		s.Status = "Pending"
		s.Issue = "no device allocated yet"
	}
	if len(results) > 0 {
		if first, ok := results[0].(map[string]any); ok {
			driver, _, _ := unstructured.NestedString(first, "driver")
			device, _, _ := unstructured.NestedString(first, "device")
			if driver != "" {
				s.Target = fmt.Sprintf("%s/%s (%d device(s))", driver, device, len(results))
			}
		}
	}
	return s
}

func summarizeResourceClaimTemplate(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "ResourceClaimTemplate",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}
	if classes := draRequestDeviceClasses(obj, "spec", "spec", "devices", "requests"); len(classes) > 0 {
		s.Type = strings.Join(classes, ", ")
	}
	return s
}

func summarizeDeviceClass(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: "DeviceClass",
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}
	selectors, _, _ := unstructured.NestedSlice(obj.Object, "spec", "selectors")
	if len(selectors) > 0 {
		s.Ready = fmt.Sprintf("%d selector(s)", len(selectors))
	}
	return s
}

func summarizeResourceSlice(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: "ResourceSlice",
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}
	driver, _, _ := unstructured.NestedString(obj.Object, "spec", "driver")
	pool, _, _ := unstructured.NestedString(obj.Object, "spec", "pool", "name")
	if driver != "" {
		s.Type = driver
	}
	if nodeName, _, _ := unstructured.NestedString(obj.Object, "spec", "nodeName"); nodeName != "" {
		s.Node = nodeName
	}
	devices, _, _ := unstructured.NestedSlice(obj.Object, "spec", "devices")
	s.Ready = fmt.Sprintf("%d device(s)", len(devices))
	if pool != "" {
		s.Ready += " in pool " + pool
	}
	return s
}

func summarizeNvidiaClusterPolicy(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: "ClusterPolicy",
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}
	state, _, _ := unstructured.NestedString(obj.Object, "status", "state")
	s.Status = state
	if state == "notReady" {
		s.Issue = "GPU Operator components not ready"
	}
	var components []string
	for _, c := range []string{"driver", "toolkit", "devicePlugin", "dcgmExporter", "migManager"} {
		if enabled, found, _ := unstructured.NestedBool(obj.Object, "spec", c, "enabled"); found && enabled {
			components = append(components, c)
		}
	}
	if len(components) > 0 {
		s.Ready = "enabled: " + strings.Join(components, ", ")
	}
	if mig, _, _ := unstructured.NestedString(obj.Object, "spec", "mig", "strategy"); mig != "" {
		s.Type = "MIG: " + mig
	}
	return s
}

func summarizeNvidiaDriver(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: "NVIDIADriver",
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}
	state, _, _ := unstructured.NestedString(obj.Object, "status", "state")
	s.Status = state
	driverType, _, _ := unstructured.NestedString(obj.Object, "spec", "driverType")
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "version")
	s.Type = driverType
	s.Version = version
	if state == "notReady" {
		s.Issue = "driver rollout not ready"
	}
	return s
}

func summarizeArgoApp(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Application",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	// Sync status
	syncStatus, _, _ := unstructured.NestedString(obj.Object, "status", "sync", "status")
	s.Status = syncStatus

	// Health status stored as issue if not Healthy
	healthStatus, _, _ := unstructured.NestedString(obj.Object, "status", "health", "status")
	if healthStatus != "" && healthStatus != "Healthy" {
		s.Issue = healthStatus
	}

	// Repo URL as extra context
	repo, _, _ := unstructured.NestedString(obj.Object, "spec", "source", "repoURL")
	if repo != "" {
		s.Image = repo // Reuse Image field for repo
	}

	return s
}

func summarizeArgoRollout(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Rollout",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	s.Status = phase

	// Strategy type
	if _, found, _ := unstructured.NestedMap(obj.Object, "spec", "strategy", "canary"); found {
		s.Strategy = "canary"
	} else if _, found, _ := unstructured.NestedMap(obj.Object, "spec", "strategy", "blueGreen"); found {
		s.Strategy = "blueGreen"
	}

	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	if replicas > 0 {
		s.Ready = formatInt64Pair(readyReplicas, replicas)
	}

	s.Issue = rolloutBlockReason(obj)

	return s
}

// A bare "Paused" phase tells an agent nothing actionable — the pause reason
// and the analysis verdict decide whether to promote, abort, or wait.
func rolloutBlockReason(obj *unstructured.Unstructured) string {
	if aborted, _, _ := unstructured.NestedBool(obj.Object, "status", "abort"); aborted {
		return "aborted; traffic is on the stable revision — retry or roll back"
	}

	var reasons []string
	pauseConditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "pauseConditions")
	for _, raw := range pauseConditions {
		condition, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if reason, ok := condition["reason"].(string); ok && reason != "" {
			reasons = append(reasons, reason)
		}
	}

	for _, run := range configrefs.RolloutAnalysisRunStatuses {
		path := append([]string{"status"}, run.Path...)
		phase, _, _ := unstructured.NestedString(obj.Object, append(path, "status")...)
		switch phase {
		case "Failed", "Error", "Inconclusive":
			name, _, _ := unstructured.NestedString(obj.Object, append(path, "name")...)
			reasons = append(reasons, fmt.Sprintf("analysis %s (AnalysisRun %s)", strings.ToLower(phase), name))
		}
	}

	if len(reasons) == 0 {
		// Progressing narrates ordinary work here ("more replicas need to be
		// updated"), so only a stuck phase makes status.message an issue.
		if phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase"); phase != "Degraded" && phase != "Paused" {
			return ""
		}
		message, _, _ := unstructured.NestedString(obj.Object, "status", "message")
		return message
	}
	return strings.Join(reasons, "; ")
}

func summarizeArgoAnalysisRun(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "AnalysisRun",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	s.Type = obj.GetLabels()["rollout-type"]

	var failing []string
	metricResults, _, _ := unstructured.NestedSlice(obj.Object, "status", "metricResults")
	for _, raw := range metricResults {
		metric, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// Argo keeps dryRun metrics out of the run's verdict, so naming one as the
		// failure would have an agent abort a rollout the controller called healthy.
		if dryRun, _ := metric["dryRun"].(bool); dryRun {
			continue
		}
		phase, _ := metric["phase"].(string)
		switch phase {
		case "Failed", "Error", "Inconclusive":
			name, _ := metric["name"].(string)
			failing = append(failing, fmt.Sprintf("%s %s", name, strings.ToLower(phase)))
		}
	}

	switch {
	case len(failing) > 0:
		s.Issue = strings.Join(failing, "; ")
	// Argo writes status.message only when a run finishes, and a finished run
	// can be fine: Argo stops a run once the Rollout no longer needs it (a
	// canary completing with background analysis, a newer revision, an abort,
	// a promote-full, a fast rollback), and that run ends Successful with
	// "Run Terminated". So the message is an issue only on a bad verdict.
	case s.Status == "Failed", s.Status == "Error", s.Status == "Inconclusive":
		s.Issue, _, _ = unstructured.NestedString(obj.Object, "status", "message")
	}

	return s
}

func summarizeFluxKustomization(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Kustomization",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	revision, _, _ := unstructured.NestedString(obj.Object, "status", "lastAppliedRevision")
	if revision != "" {
		s.Version = revision
	}

	return s
}

func summarizeFluxHelmRelease(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "HelmRelease",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	// Reuse Image field for chart name. The recorded one goes with Version; the
	// spec may already name another chart, or a path.
	s.Image, _ = gitops.FluxReleasedChart(obj)
	if s.Image == "" {
		s.Image, _, _ = unstructured.NestedString(obj.Object, "spec", "chart", "spec", "chart")
	}

	if deployed := gitops.FluxDeployedRelease(obj); deployed != nil {
		s.Version = deployed.ChartVersion
	}
	if s.Version == "" { // before v2
		s.Version, _, _ = unstructured.NestedString(obj.Object, "status", "lastAppliedRevision")
	}

	return s
}

func summarizeGateway(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Gateway",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	className, _, _ := unstructured.NestedString(obj.Object, "spec", "gatewayClassName")
	s.Type = className

	s.Status = extractReadyCondition(obj)

	return s
}

// CustomResourceDefinitionSummary carries the served API identity of an
// apiextensions.k8s.io CustomResourceDefinition. Name fields prefer
// status.acceptedNames (what Kubernetes actually serves) over spec.names.
type CustomResourceDefinitionSummary struct {
	Group                 string   `json:"group,omitempty"`
	Kind                  string   `json:"kind,omitempty"`
	Plural                string   `json:"plural,omitempty"`
	Scope                 string   `json:"scope,omitempty"`
	ServedVersions        []string `json:"servedVersions,omitempty"`
	ServedVersionsOmitted int      `json:"servedVersionsOmitted,omitempty"`
	ShortNames            []string `json:"shortNames,omitempty"`
	ShortNamesOmitted     int      `json:"shortNamesOmitted,omitempty"`
}

const (
	maxCRDSummaryVersions   = 10
	maxCRDSummaryShortNames = 10
)

func summarizeCustomResourceDefinition(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	group, _, _ := unstructured.NestedString(obj.Object, "spec", "group")
	scope, _, _ := unstructured.NestedString(obj.Object, "spec", "scope")

	namesCond, hasNames := conditions.Find(obj, "NamesAccepted")
	namesRejected := hasNames && namesCond.Status == "False"
	namesIssue := ""
	if namesRejected {
		namesIssue = namesCond.Reason
		if namesIssue == "" {
			namesIssue = "NamesNotAccepted"
		}
	}

	// Read kind/plural/shortNames from status.acceptedNames whenever Kubernetes
	// has populated it or rejected NamesAccepted — even if kind/plural are
	// empty — so rejected spec.names edits are never advertised as served.
	// Fall back to spec.names only when names have not been rejected and
	// status.acceptedNames is absent.
	nameSection, nameKey := "spec", "names"
	if acceptedMap, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "acceptedNames"); namesRejected || (found && acceptedMap != nil) {
		nameSection, nameKey = "status", "acceptedNames"
	}
	kind, _, _ := unstructured.NestedString(obj.Object, nameSection, nameKey, "kind")
	plural, _, _ := unstructured.NestedString(obj.Object, nameSection, nameKey, "plural")

	var shortNames []string
	shortNamesOmitted := 0
	if rawShort, found, _ := unstructured.NestedFieldNoCopy(obj.Object, nameSection, nameKey, "shortNames"); found {
		if list, ok := rawShort.([]any); ok {
			for _, item := range list {
				sn, ok := item.(string)
				if !ok || sn == "" {
					continue
				}
				if len(shortNames) < maxCRDSummaryShortNames {
					shortNames = append(shortNames, sn)
				} else {
					shortNamesOmitted++
				}
			}
		}
	}

	var servedVersions []string
	servedVersionsOmitted := 0
	if rawVersions, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "versions"); found {
		if versions, ok := rawVersions.([]any); ok {
			for _, v := range versions {
				vm, ok := v.(map[string]any)
				if !ok {
					continue
				}
				served, _ := vm["served"].(bool)
				name, _ := vm["name"].(string)
				if !served || name == "" {
					continue
				}
				if len(servedVersions) < maxCRDSummaryVersions {
					servedVersions = append(servedVersions, name)
				} else {
					servedVersionsOmitted++
				}
			}
		}
	}

	if group != "" || kind != "" || plural != "" || scope != "" || len(servedVersions) > 0 || len(shortNames) > 0 {
		s.CustomResourceDefinition = &CustomResourceDefinitionSummary{
			Group:                 group,
			Kind:                  kind,
			Plural:                plural,
			Scope:                 scope,
			ServedVersions:        servedVersions,
			ServedVersionsOmitted: servedVersionsOmitted,
			ShortNames:            shortNames,
			ShortNamesOmitted:     shortNamesOmitted,
		}
	}

	if estCond, hasEst := conditions.Find(obj, "Established"); hasEst {
		if estCond.Status == "True" {
			s.Status = "Established"
			if namesRejected {
				s.Issue = namesIssue
			}
			return s
		}
		if namesRejected {
			s.Status = namesIssue
			s.Issue = namesIssue
			return s
		}
		s.Status = conditionStatusText("Established", estCond.Status, estCond.Reason)
		if estCond.Status == "False" {
			s.Issue = s.Status
		}
		return s
	}
	if namesRejected {
		s.Status = namesIssue
		s.Issue = namesIssue
		return s
	}
	s.Status = extractReadyCondition(obj)
	return s
}

func summarizeGenericCRD(obj *unstructured.Unstructured, pause resourcecontext.CrossplanePauseState) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	if facts := sveltos.DescribeForDisplay(obj); facts != nil {
		s.Status = facts.State
		spec, _ := obj.Object["spec"].(map[string]any)
		status, _ := obj.Object["status"].(map[string]any)
		message, _ := status["failureMessage"].(string)
		s.Issue = sveltos.SafeControllerMessage(message)
		switch obj.GetKind() {
		case "SveltosCluster":
			s.Version, _ = status["version"].(string)
			s.Connection, _ = status["connectionStatus"].(string)
			s.Paused = spec["paused"] == true
			s.PullMode = spec["pullMode"] == true
		case "ClusterSummary":
			owner, cluster := sveltos.SummaryRefs(obj)
			if owner.Name != "" {
				s.Owner = owner.Kind + "/" + owner.Name
			}

			if cluster.Name != "" {
				s.Target = cluster.Kind + "/" + cluster.Namespace + "/" + cluster.Name
			}
			s.Status, s.Issue = facts.SummaryResult(obj)
		default:
			_, s.Paused = obj.GetAnnotations()[sveltos.PauseAnnotation]
			if mode, _ := spec["syncMode"].(string); mode != "Continuous" {
				s.Strategy = mode
			}
			if reason, _ := status["suspensionReason"].(string); facts.State == "Suspended" {
				s.Issue = sveltos.SafeControllerMessage(reason)
			}
			if failures := sveltos.FailedTargets(obj); s.Issue == "" && len(failures) > 0 {
				failure := failures[0]
				s.Issue = failure.Target.Kind + "/" + failure.Target.Namespace + "/" + failure.Target.Name + ": " + failure.Message
			}
		}
		if chars := []rune(s.Issue); len(chars) > 200 {
			s.Issue = string(chars[:200]) + "…"
		}
		return s
	}
	if pause != "" {
		if ready, found := conditions.Find(obj, "Ready"); found {
			s.Ready = ready.Status
		} else if available, found := conditions.Find(obj, "Available"); found {
			s.Ready = available.Status
		}
	}

	// Gateway API policies (GEP-713) report per-ancestor, at
	// status.ancestors[].conditions, so the top-level lookups below find
	// nothing and the status comes back empty. Matched on the shape rather
	// than on a list of kinds: every implementation shares it, and Radar
	// should read one it has never heard of.
	if status, ok := gatewayPolicyStatus(obj); ok {
		s.Status = status
		s.Issue = failingConditionText(obj, status, pause)
		return s
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	s.Status = genericCRDConditionStatus(obj)
	if s.Status == "" {
		s.Status = phase
	}
	if s.Status == "" {
		s.Status = failingConditionText(obj, "", pause)
	}
	if s.Status == "" {
		s.Status = extractReadyCondition(obj)
	}
	// A failure the status text doesn't already name: Ready=True with
	// Synced=False means the last change was not applied.
	s.Issue = failingConditionText(obj, s.Status, pause)

	return s
}

// genericCRDConditionStatus reads the conditions that describe readiness, and
// returns "" when none does. A condition whose polarity Radar doesn't know
// (Progressing=False on a settled object) says less than the phase.
func genericCRDConditionStatus(obj *unstructured.Unstructured) string {
	if notReady, _ := conditions.Find(obj, "NotReady"); notReady.Status == "True" {
		return failingText("NotReady", "True", notReady.Reason)
	}
	for _, condType := range []string{"Ready", "Available", "Synced"} {
		cond, found := conditions.Find(obj, condType)
		if !found {
			continue
		}
		if conditions.IsCompletedReadiness(obj, condType, cond.Reason) {
			return ""
		}
		return conditionStatusText(condType, cond.Status, cond.Reason)
	}
	if failed, _ := conditions.Find(obj, "Failed"); failed.Status == "True" {
		return failingText("Failed", "True", failed.Reason)
	}
	return ""
}

// failingConditionText names the first failing condition that shown doesn't
// already name, or "" when none does. Unlike Issues it doesn't wait for the
// controller to observe the latest generation: this is what the object records.
// A paused Crossplane object keeps its failures even with spec.suspend set, which
// there belongs to what it composes.
func failingConditionText(obj *unstructured.Unstructured, shown string, pause resourcecontext.CrossplanePauseState) string {
	if pause == "" && conditions.IsSuspended(obj) {
		return ""
	}
	failing := func(condTypes []string, status string) string {
		for _, condType := range condTypes {
			cond, _ := conditions.Find(obj, condType)
			paused := condType == "Synced" && cond.Reason == "ReconcilePaused"
			if cond.Status == status && !paused && !conditions.IsInProgressForIssues(cond.Reason) && !conditions.IsCompletedReadiness(obj, condType, cond.Reason) {
				if text := failingText(condType, status, cond.Reason); text != shown {
					return text
				}
			}
		}
		return ""
	}
	if text := failing(conditions.DefaultFalseConditionTypes, "False"); text != "" {
		return text
	}
	return failing(conditions.DefaultTrueConditionTypes, "True")
}

func conditionStatusText(condType, status, reason string) string {
	switch status {
	case "True":
		return condType
	case "False":
		if reason != "" {
			return reason
		}
		return "Not" + condType
	default:
		if reason != "" {
			return condType + "=Unknown (" + reason + ")"
		}
		return condType + "=Unknown"
	}
}

func failingText(condType, status, reason string) string {
	switch {
	case condType == "Degraded":
		return condType
	case reason != "":
		return reason
	case status == "True":
		return condType
	}
	return "Not" + condType
}

// gatewayPolicyStatus summarizes a Gateway API PolicyStatus, aggregated across
// the ancestors a policy attaches to. The second return reports whether the
// object carries one at all.
//
// Failures are checked before acceptance, which is the reverse of
// extractReadyCondition. A policy is routinely Accepted=True and
// Programmed=False — the controller took ownership and then could not apply it
// — and reading acceptance first calls that healthy. Mirrors
// getGatewayPolicyStatus in packages/k8s-ui.
// policyAncestorLabel identifies the ancestor a failure belongs to. GEP-713
// keys an ancestor's status on the full ancestorRef plus the controllerName —
// the same Gateway can appear once per controller, section, or kind — so the
// label carries the short parts outright; the long controllerName is appended
// by the caller only when two labels would otherwise collide.
func policyAncestorLabel(ancestor map[string]any) string {
	ref, _ := ancestor["ancestorRef"].(map[string]any)
	name, _ := ref["name"].(string)
	if name == "" {
		return ""
	}
	label := name
	if ns, _ := ref["namespace"].(string); ns != "" {
		label = ns + "/" + name
	}
	prefix := ""
	if kind, _ := ref["kind"].(string); kind != "" && kind != "Gateway" {
		prefix = kind
	}
	if group, _ := ref["group"].(string); group != "" && group != "gateway.networking.k8s.io" {
		if prefix != "" {
			prefix += "." + group
		} else {
			prefix = group
		}
	}
	if prefix != "" {
		label = prefix + " " + label
	}
	if section, _ := ref["sectionName"].(string); section != "" {
		label += ":" + section
	}
	switch port := ref["port"].(type) {
	case int64:
		label += fmt.Sprintf(":%d", port)
	case float64:
		label += fmt.Sprintf(":%d", int64(port))
	}
	return label
}

type policyFailureDetail struct {
	label      string
	controller string
	problem    string
}

// Reasons are usually short CamelCase tokens, but the API allows 1024 chars
// and this reader accepts any CRD with an ancestors array, so the in-text list
// is capped rather than trusted to stay small.
const maxPolicyFailureDetails = 4

// Collisions are counted across every ancestor, not just the failed ones: a
// failure and a success for the same Gateway under different controllers must
// still say which controller failed.
func renderPolicyFailureDetails(failures []policyFailureDetail, labelCounts map[string]int) string {
	entries := make([]string, 0, len(failures))
	for _, f := range failures {
		label := f.label
		if label != "" && labelCounts[f.label] > 1 && f.controller != "" {
			label += " (" + f.controller + ")"
		}
		if label != "" {
			entries = append(entries, label+": "+f.problem)
		} else {
			entries = append(entries, f.problem)
		}
	}
	if len(entries) > maxPolicyFailureDetails {
		hidden := len(entries) - maxPolicyFailureDetails
		return strings.Join(entries[:maxPolicyFailureDetails], "; ") + fmt.Sprintf("; +%d more", hidden)
	}
	return strings.Join(entries, "; ")
}

func gatewayPolicyStatus(obj *unstructured.Unstructured) (string, bool) {
	// NoCopy rather than NestedSlice: this is a read-only summary on a request
	// path, and NestedSlice deep-copies every ancestor — and panics outright on
	// content it cannot copy rather than returning an error.
	raw, found, err := unstructured.NestedFieldNoCopy(obj.Object, "status", "ancestors")
	if !found || err != nil {
		return "", false
	}
	ancestors, ok := raw.([]any)
	if !ok {
		return "", false
	}
	// Not a verdict: a policy that also publishes top-level conditions is left
	// to those, and one that says nothing at all is left to render as absent.
	if len(ancestors) == 0 {
		return "", false
	}

	failed, degraded, accepted := 0, 0, 0
	// Tracked apart, not in one slot: a warning on the first ancestor and a
	// failure on the second would otherwise report the warning's text with the
	// failure's count, reading as though the warning was the failure.
	failure, warning := "", ""
	// Ancestors can fail for different reasons; reporting the first with a count
	// would claim they all failed that way.
	failureReasons := map[string]struct{}{}
	// Which Gateway failed with what. MCP has no tooltip channel, so on mixed
	// reasons this rides in the text itself.
	var failureDetails []policyFailureDetail
	ancestorLabelCounts := map[string]int{}
	verdict := ""

	for _, a := range ancestors {
		aMap, ok := a.(map[string]any)
		if !ok {
			continue
		}
		if label := policyAncestorLabel(aMap); label != "" {
			ancestorLabelCounts[label]++
		}
		rawConds, _, _ := unstructured.NestedFieldNoCopy(aMap, "conditions")
		conds, _ := rawConds.([]any)

		broke, warned := "", ""
		hasAccepted := false
		for _, c := range conds {
			cond, ok := c.(map[string]any)
			if !ok {
				continue
			}
			condType, _ := cond["type"].(string)
			condStatus, _ := cond["status"].(string)
			reason, _ := cond["reason"].(string)
			switch {
			case isPolicyEffectCondition(condType) && condStatus == "False":
				// A controller still converging is not a failure: GEP-713 lists
				// Reconciling as a legitimate state on the way to applied.
				if policyTransientReasons[reason] {
					if warned == "" {
						warned = reason
					}
				} else if broke == "" {
					broke = policyProblem(cond, condType, false)
				}
			case (condType == "Degraded" || condType == "Warning") && condStatus == "True":
				if warned == "" {
					warned = policyProblem(cond, condType, true)
				}
			case isPolicyEffectCondition(condType) && condStatus == "True" && policyQualifiedReasons[reason]:
				// Partially applied is not applied.
				if warned == "" {
					warned = reason
				}
			case isPolicyVerdictCondition(condType) && condStatus == "True":
				// GKE reports a healthy policy as Attached=True with no
				// Accepted condition, so checking only Accepted read it as
				// pending. ResolvedRefs is excluded: refs resolving is a
				// precondition, not a statement that the policy applies.
				hasAccepted = true
				if verdict == "" {
					verdict = condType
				}
			}
		}

		switch {
		case broke != "":
			failed++
			if failure == "" {
				failure = broke
			}
			failureReasons[broke] = struct{}{}
			controller, _ := aMap["controllerName"].(string)
			failureDetails = append(failureDetails, policyFailureDetail{
				label:      policyAncestorLabel(aMap),
				controller: controller,
				problem:    broke,
			})
		case warned != "":
			degraded++
			if warning == "" {
				warning = warned
			}
		case hasAccepted:
			accepted++
		}
	}

	total := len(ancestors)
	scope := func(n int) string {
		if total > 1 {
			return fmt.Sprintf(" (%d/%d)", n, total)
		}
		return ""
	}

	switch {
	case failed > 0:
		if len(failureReasons) > 1 {
			return fmt.Sprintf("%d/%d failed (%s)", failed, total, renderPolicyFailureDetails(failureDetails, ancestorLabelCounts)), true
		}
		return failure + scope(failed), true
	case degraded > 0:
		return warning + scope(degraded), true
	case accepted == total:
		if verdict != "" {
			return verdict, true
		}
		return "Accepted", true
	default:
		return "Pending" + scope(total-accepted), true
	}
}

// Conditions that describe whether the policy took effect. Accepted is
// GEP-713's own verdict; Programmed and ResolvedRefs are how Gateway API and
// its implementations report that a policy the controller took on could not be
// applied, and Attached is GKE's equivalent.
func isPolicyEffectCondition(t string) bool {
	switch t {
	case "Accepted", "Attached", "Programmed", "ResolvedRefs":
		return true
	}
	return false
}

// isPolicyVerdictCondition reports the subset of effect conditions that mean
// the policy took effect when True. A condition can be conclusive when False
// and say nothing when True, which is why this is not the same set.
func isPolicyVerdictCondition(t string) bool {
	switch t {
	case "Accepted", "Attached", "Programmed":
		return true
	}
	return false
}

// Reasons that mean not-settled-yet rather than failed.
var policyTransientReasons = map[string]bool{
	"Reconciling": true, "Pending": true,
}

// A True condition can still be qualified: partial application is not success.
var policyQualifiedReasons = map[string]bool{
	"PartiallyProgrammed": true,
	"PartiallyValid":      true,
}

// policyProblem prefers the controller's reason, which names the actual
// failure (ResourceNotFound, Conflicted, NotAllowed) where the type does not.
//
// The reason-less fallback reads "NotAccepted" here and "Not Accepted" in the
// TypeScript reader. That is deliberate rather than drift: this file's other
// summarizers already use the unspaced form for MCP output, while the UI spells
// it for a human to read. Every case where a controller supplied a reason —
// which is nearly all of them — is identical in both.
//
// The fallback follows the condition's polarity: Accepted=False reads as
// NotAccepted, but Warning=True means there *is* a warning and the same
// construction would render NotWarning, inverting it.
func policyProblem(cond map[string]any, condType string, trueMeansTrouble bool) string {
	if reason, _ := cond["reason"].(string); reason != "" {
		return reason
	}
	if condType == "" {
		return "Failed"
	}
	if trueMeansTrouble {
		return condType
	}
	return "Not" + condType
}

// extractReadyCondition extracts the most informative condition from status.conditions.
// Priority: Ready > Available > Synced > first condition.
func extractReadyCondition(obj *unstructured.Unstructured) string {
	conditions, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !found || len(conditions) == 0 {
		return ""
	}

	priority := map[string]int{"Ready": 0, "Available": 1, "Synced": 2}
	bestPriority := 999
	bestStatus := ""

	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok {
			continue
		}
		condType, _ := cond["type"].(string)
		condStatus, _ := cond["status"].(string)

		p, known := priority[condType]
		if known && p < bestPriority {
			bestPriority = p
			reason, _ := cond["reason"].(string)
			bestStatus = conditionStatusText(condType, condStatus, reason)
		}
	}

	// If no priority condition found, use first condition
	if bestStatus == "" {
		cond, ok := conditions[0].(map[string]any)
		if ok {
			condType, _ := cond["type"].(string)
			condStatus, _ := cond["status"].(string)
			var reason string
			if condStatus == "Unknown" {
				reason, _ = cond["reason"].(string)
			}
			bestStatus = conditionStatusText(condType, condStatus, reason)
		}
	}

	return bestStatus
}

func formatInt64Pair(a, b int64) string {
	return fmt.Sprintf("%d/%d", a, b)
}

func summarizeKarpenterNodePool(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "NodePool",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	// Disruption policy
	policy, _, _ := unstructured.NestedString(obj.Object, "spec", "disruption", "consolidationPolicy")
	if policy != "" {
		s.Strategy = policy
	}

	// Limits (CPU/memory)
	limits, found, _ := unstructured.NestedMap(obj.Object, "spec", "limits")
	if found {
		var limitParts []string
		if cpu, ok := limits["cpu"]; ok {
			limitParts = append(limitParts, fmt.Sprintf("cpu:%v", cpu))
		}
		if mem, ok := limits["memory"]; ok {
			limitParts = append(limitParts, fmt.Sprintf("mem:%v", mem))
		}
		if len(limitParts) > 0 {
			s.Capacity = strings.Join(limitParts, ",")
		}
	}

	// Requirement count
	reqs, found, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", "requirements")
	if found && len(reqs) > 0 {
		s.Ready = fmt.Sprintf("%d requirements", len(reqs))
	}

	return s
}

func summarizeKarpenterNodeClaim(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "NodeClaim",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	// Instance type from status
	instanceType, _, _ := unstructured.NestedString(obj.Object, "status", "instanceType")
	if instanceType != "" {
		s.Type = instanceType
	}

	// Node name from status
	nodeName, _, _ := unstructured.NestedString(obj.Object, "status", "nodeName")
	if nodeName != "" {
		s.Node = nodeName
	}

	// Capacity from status
	capacity, found, _ := unstructured.NestedMap(obj.Object, "status", "capacity")
	if found {
		var capParts []string
		if cpu, ok := capacity["cpu"]; ok {
			capParts = append(capParts, fmt.Sprintf("cpu:%v", cpu))
		}
		if mem, ok := capacity["memory"]; ok {
			capParts = append(capParts, fmt.Sprintf("mem:%v", mem))
		}
		if len(capParts) > 0 {
			s.Capacity = strings.Join(capParts, ",")
		}
	}

	return s
}

func summarizeKedaScaledObject(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "ScaledObject",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = kedaScalerStatus(obj)

	// Target ref
	if apiVersion, kind, name, ok := configrefs.KEDAScaleTarget(obj); ok {
		group := resourceid.GroupFromAPIVersion(apiVersion)
		if group == "" {
			group = "core"
		}
		s.Target = fmt.Sprintf("%s (%s)/%s", kind, group, name)
	}

	// Min/max replicas
	minReplicas, found, _ := unstructured.NestedInt64(obj.Object, "spec", "minReplicaCount")
	if found {
		min32 := int32(minReplicas)
		s.MinReplicas = &min32
	}
	maxReplicas, found, _ := unstructured.NestedInt64(obj.Object, "spec", "maxReplicaCount")
	if found {
		s.MaxReplicas = int32(maxReplicas)
	}

	// Trigger types
	triggers, found, _ := unstructured.NestedSlice(obj.Object, "spec", "triggers")
	if found && len(triggers) > 0 {
		s.Ready = fmt.Sprintf("triggers: %s", extractTriggerTypes(triggers))
	}

	return s
}

func kedaScalerStatus(obj *unstructured.Unstructured) string {
	verdict, ok := health.KEDAScalerVerdict(obj)
	if !ok {
		return extractReadyCondition(obj)
	}
	pause := health.KEDAPauseOf(obj)
	if pause.Replicas == nil || verdict.Level != health.LevelNeutral {
		return verdict.Reason
	}
	count := fmt.Sprintf("%d replicas", *pause.Replicas)
	if *pause.Replicas == 1 {
		count = "1 replica"
	}
	if pause.Reported && !pause.ReplicasReported {
		return verdict.Reason + ", " + count + " requested"
	}
	return verdict.Reason + " at " + count
}

func summarizeKedaScaledJob(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "ScaledJob",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = kedaScalerStatus(obj)

	// Job target
	targetName, _, _ := unstructured.NestedString(obj.Object, "spec", "jobTargetRef", "name")
	if targetName != "" {
		s.Target = targetName
	}

	// Max replicas
	maxReplicas, found, _ := unstructured.NestedInt64(obj.Object, "spec", "maxReplicaCount")
	if found {
		s.MaxReplicas = int32(maxReplicas)
	}

	// Scaling strategy
	strategy, _, _ := unstructured.NestedString(obj.Object, "spec", "scalingStrategy", "strategy")
	if strategy != "" {
		s.Strategy = strategy
	}

	// Trigger types
	triggers, tfound, _ := unstructured.NestedSlice(obj.Object, "spec", "triggers")
	if tfound && len(triggers) > 0 {
		s.Ready = fmt.Sprintf("triggers: %s", extractTriggerTypes(triggers))
	}

	return s
}

func summarizeKedaTriggerAuthentication(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	var sources []string
	secretRefs, found, _ := unstructured.NestedSlice(obj.Object, "spec", "secretTargetRef")
	if found && len(secretRefs) > 0 {
		sources = append(sources, fmt.Sprintf("%d secrets", len(secretRefs)))
	}
	envVars, found, _ := unstructured.NestedSlice(obj.Object, "spec", "env")
	if found && len(envVars) > 0 {
		sources = append(sources, fmt.Sprintf("%d env", len(envVars)))
	}
	_, found, _ = unstructured.NestedMap(obj.Object, "spec", "hashiCorpVault")
	if found {
		sources = append(sources, "vault")
	}
	_, found, _ = unstructured.NestedMap(obj.Object, "spec", "azureKeyVault")
	if found {
		sources = append(sources, "azure-kv")
	}
	_, found, _ = unstructured.NestedMap(obj.Object, "spec", "awsSecretManager")
	if found {
		sources = append(sources, "aws-sm")
	}

	if len(sources) > 0 {
		s.Ready = strings.Join(sources, ", ")
	}

	return s
}

// extractTriggerTypes returns a deduplicated comma-separated list of trigger types from a triggers slice.
func extractTriggerTypes(triggers []any) string {
	seen := map[string]bool{}
	var types []string
	for _, t := range triggers {
		trigger, ok := t.(map[string]any)
		if !ok {
			continue
		}
		trigType, _ := trigger["type"].(string)
		if trigType != "" && !seen[trigType] {
			seen[trigType] = true
			types = append(types, trigType)
		}
	}
	return strings.Join(types, ", ")
}

func summarizeKarpenterNodeClass(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: obj.GetKind(),
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractReadyCondition(obj)

	// IAM role
	role, _, _ := unstructured.NestedString(obj.Object, "spec", "role")
	if role != "" {
		s.Type = role
	}

	// AMI selector
	amiTerms, found, _ := unstructured.NestedSlice(obj.Object, "spec", "amiSelectorTerms")
	if found && len(amiTerms) > 0 {
		if term, ok := amiTerms[0].(map[string]any); ok {
			if alias, ok := term["alias"].(string); ok {
				s.Image = alias
			} else if id, ok := term["id"].(string); ok {
				s.Image = id
			}
		}
	}

	// Volume info
	blockDevices, found, _ := unstructured.NestedSlice(obj.Object, "spec", "blockDeviceMappings")
	if found && len(blockDevices) > 0 {
		if bd, ok := blockDevices[0].(map[string]any); ok {
			if ebs, ok := bd["ebs"].(map[string]any); ok {
				var volParts []string
				if volType, ok := ebs["volumeType"].(string); ok {
					volParts = append(volParts, volType)
				}
				if volSize, ok := ebs["volumeSize"].(string); ok {
					volParts = append(volParts, volSize)
				}
				if len(volParts) > 0 {
					s.Capacity = strings.Join(volParts, " ")
				}
			}
		}
	}

	return s
}

func summarizeGatewayClass(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind: "GatewayClass",
		Name: obj.GetName(),
		Age:  age(obj.GetCreationTimestamp().Time),
	}

	// Accepted condition
	s.Status = extractReadyCondition(obj)

	// Controller name
	controllerName, _, _ := unstructured.NestedString(obj.Object, "spec", "controllerName")
	if controllerName != "" {
		s.Type = controllerName
	}

	return s
}

func summarizeGatewayRoute(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      obj.GetKind(),
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	// Gateway API routes use status.parents[].conditions, not status.conditions
	parents, found, _ := unstructured.NestedSlice(obj.Object, "status", "parents")
	if found && len(parents) > 0 {
		allAccepted := true
		anyRejected := false
		checkedAny := false
		for _, p := range parents {
			pMap, ok := p.(map[string]any)
			if !ok {
				continue
			}
			conds, _, _ := unstructured.NestedSlice(pMap, "conditions")
			for _, c := range conds {
				cond, ok := c.(map[string]any)
				if !ok {
					continue
				}
				if cond["type"] == "Accepted" {
					checkedAny = true
					if cond["status"] != "True" {
						allAccepted = false
						if cond["status"] == "False" {
							anyRejected = true
						}
					}
				}
			}
		}
		if !checkedAny {
			// No Accepted conditions found — can't determine status
		} else if allAccepted {
			s.Status = "Accepted"
		} else if anyRejected {
			s.Status = "NotAccepted"
		} else {
			s.Status = "Pending"
		}
	}

	// Parent gateway names
	parentRefs, found, _ := unstructured.NestedSlice(obj.Object, "spec", "parentRefs")
	if found {
		var names []string
		for _, ref := range parentRefs {
			refMap, ok := ref.(map[string]any)
			if !ok {
				continue
			}
			name, _ := refMap["name"].(string)
			if name != "" {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			s.Type = strings.Join(names, ", ")
		}
	}

	// Hostnames
	hostnames, found, _ := unstructured.NestedStringSlice(obj.Object, "spec", "hostnames")
	if found && len(hostnames) > 0 {
		s.Ready = strings.Join(hostnames, ", ")
	}

	// Rules count as strategy field
	rules, found, _ := unstructured.NestedSlice(obj.Object, "spec", "rules")
	if found && len(rules) > 0 {
		s.Strategy = fmt.Sprintf("%d rules", len(rules))
	}

	return s
}

func summarizeContourHTTPProxy(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "HTTPProxy",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	// Status from currentStatus field
	currentStatus, _, _ := unstructured.NestedString(obj.Object, "status", "currentStatus")
	if currentStatus != "" {
		s.Status = currentStatus
	} else {
		// Contour uses "Valid" condition, not "Ready"
		s.Status = extractConditionByType(obj, "Valid")
	}

	// FQDN
	fqdn, _, _ := unstructured.NestedString(obj.Object, "spec", "virtualhost", "fqdn")
	if fqdn != "" {
		s.Type = fqdn
	}

	// Route and service counts
	routes, found, _ := unstructured.NestedSlice(obj.Object, "spec", "routes")
	svcCount := 0
	if found {
		for _, r := range routes {
			if rm, ok := r.(map[string]any); ok {
				if svcs, _, _ := unstructured.NestedSlice(rm, "services"); svcs != nil {
					svcCount += len(svcs)
				}
			}
		}
	}
	// Also count tcpproxy services
	tcpSvcs, tcpFound, _ := unstructured.NestedSlice(obj.Object, "spec", "tcpproxy", "services")
	if tcpFound {
		svcCount += len(tcpSvcs)
	}
	if len(routes) > 0 || svcCount > 0 {
		s.Strategy = fmt.Sprintf("%d routes, %d services", len(routes), svcCount)
	}

	// Includes count
	includes, found, _ := unstructured.NestedSlice(obj.Object, "spec", "includes")
	if found && len(includes) > 0 {
		s.Ready = fmt.Sprintf("%d includes", len(includes))
	}

	return s
}

// --- Cluster API (CAPI) summarizers ---

func summarizeCAPICluster(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Cluster",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase != "" {
		s.Status = phase
	} else {
		s.Status = extractCAPICondition(obj)
	}

	// Version from topology
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "topology", "version")
	if version != "" {
		s.Version = version
	}

	// Control plane endpoint
	host, _, _ := unstructured.NestedString(obj.Object, "spec", "controlPlaneEndpoint", "host")
	port, _, _ := unstructured.NestedInt64(obj.Object, "spec", "controlPlaneEndpoint", "port")
	if host != "" {
		s.Target = fmt.Sprintf("%s:%d", host, port)
	}

	// Cluster class
	className, _, _ := unstructured.NestedString(obj.Object, "spec", "topology", "class")
	if className != "" {
		s.Type = className
	}

	return s
}

func summarizeCAPIMachine(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "Machine",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase != "" {
		s.Status = phase
	} else {
		s.Status = extractCAPICondition(obj)
	}

	// Version
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "version")
	if version != "" {
		s.Version = version
	}

	// Node ref
	nodeName, _, _ := unstructured.NestedString(obj.Object, "status", "nodeRef", "name")
	if nodeName != "" {
		s.Node = nodeName
	}

	// Provider — parse from providerID or infrastructureRef
	providerID, _, _ := unstructured.NestedString(obj.Object, "spec", "providerID")
	if providerID != "" {
		s.Type = parseProviderName(providerID)
	} else {
		infraKind, _, _ := unstructured.NestedString(obj.Object, "spec", "infrastructureRef", "kind")
		if infraKind != "" {
			s.Type = infraKind
		}
	}

	return s
}

func summarizeCAPIMachineDeployment(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "MachineDeployment",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase != "" {
		s.Status = phase
	} else {
		s.Status = extractCAPICondition(obj)
	}

	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	if replicas > 0 {
		s.Ready = formatInt64Pair(readyReplicas, replicas)
	}

	// Version from template
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "spec", "version")
	if version != "" {
		s.Version = version
	}

	// Strategy
	strategyType, _, _ := unstructured.NestedString(obj.Object, "spec", "strategy", "type")
	if strategyType != "" {
		s.Strategy = strategyType
	}

	return s
}

func summarizeCAPIMachineSet(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "MachineSet",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase != "" {
		s.Status = phase
	} else {
		s.Status = extractCAPICondition(obj)
	}

	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	if replicas > 0 {
		s.Ready = formatInt64Pair(readyReplicas, replicas)
	}

	return s
}

func summarizeCAPIMachinePool(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "MachinePool",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase != "" {
		s.Status = phase
	} else {
		s.Status = extractCAPICondition(obj)
	}

	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	if replicas > 0 {
		s.Ready = formatInt64Pair(readyReplicas, replicas)
	}

	return s
}

func summarizeCAPIClusterClass(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "ClusterClass",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractCAPICondition(obj)

	// Count variables and patches
	variables, _, _ := unstructured.NestedSlice(obj.Object, "spec", "variables")
	patches, _, _ := unstructured.NestedSlice(obj.Object, "spec", "patches")
	if len(variables) > 0 || len(patches) > 0 {
		s.Ready = fmt.Sprintf("%d vars, %d patches", len(variables), len(patches))
	}

	return s
}

func summarizeCAPIMachineHealthCheck(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "MachineHealthCheck",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractCAPICondition(obj)

	// Expected vs healthy machines
	expectedMachines, _, _ := unstructured.NestedInt64(obj.Object, "status", "expectedMachines")
	currentHealthy, _, _ := unstructured.NestedInt64(obj.Object, "status", "currentHealthy")
	if expectedMachines > 0 {
		s.Ready = formatInt64Pair(currentHealthy, expectedMachines)
	}

	// Cluster name
	clusterName, _, _ := unstructured.NestedString(obj.Object, "spec", "clusterName")
	if clusterName != "" {
		s.Target = clusterName
	}

	return s
}

func summarizeCAPIKubeadmControlPlane(obj *unstructured.Unstructured) *ResourceSummary {
	s := &ResourceSummary{
		Kind:      "KubeadmControlPlane",
		Name:      obj.GetName(),
		Namespace: obj.GetNamespace(),
		Age:       age(obj.GetCreationTimestamp().Time),
	}

	s.Status = extractCAPICondition(obj)

	replicas, _, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	readyReplicas, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
	if replicas > 0 {
		s.Ready = formatInt64Pair(readyReplicas, replicas)
	}

	// Version
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "version")
	if version != "" {
		s.Version = version
	}

	return s
}

// extractCAPICondition reads conditions from a CAPI resource, handling both
// v1beta1 (status.conditions) and v1beta2 (status.v1beta2.conditions) layouts.
func extractCAPICondition(obj *unstructured.Unstructured) string {
	// Try v1beta2 first
	conditions, found, _ := unstructured.NestedSlice(obj.Object, "status", "v1beta2", "conditions")
	if !found || len(conditions) == 0 {
		conditions, found, _ = unstructured.NestedSlice(obj.Object, "status", "conditions")
	}
	if !found || len(conditions) == 0 {
		return ""
	}

	priority := map[string]int{"Ready": 0, "Available": 1}
	bestPriority := 999
	bestStatus := ""

	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok {
			continue
		}
		condType, _ := cond["type"].(string)
		condStatus, _ := cond["status"].(string)

		p, known := priority[condType]
		if known && p < bestPriority {
			bestPriority = p
			reason, _ := cond["reason"].(string)
			bestStatus = conditionStatusText(condType, condStatus, reason)
		}
	}

	return bestStatus
}

// parseProviderName extracts a short provider label from a CAPI providerID URI.
// e.g., "aws:///us-east-1a/i-123" → "AWS/us-east-1a", "gce:///proj/zone/inst" → "GCP/zone"
func parseProviderName(providerID string) string {
	switch {
	case strings.HasPrefix(providerID, "aws://"):
		parts := strings.Split(strings.TrimPrefix(providerID, "aws:///"), "/")
		if len(parts) >= 1 && parts[0] != "" {
			return "AWS/" + parts[0]
		}
		return "AWS"
	case strings.HasPrefix(providerID, "gce://"):
		parts := strings.Split(strings.TrimPrefix(providerID, "gce:///"), "/")
		if len(parts) >= 2 && parts[1] != "" {
			return "GCP/" + parts[1]
		}
		return "GCP"
	case strings.HasPrefix(providerID, "azure://"):
		return "Azure"
	case strings.HasPrefix(providerID, "vsphere://"):
		return "vSphere"
	case strings.HasPrefix(providerID, "docker://"):
		return "Docker"
	}
	if i := strings.Index(providerID, ":"); i > 0 {
		return providerID[:i]
	}
	return providerID
}

// extractConditionByType extracts the status of a specific condition type from a K8s resource.
func extractConditionByType(obj *unstructured.Unstructured, conditionType string) string {
	conditions, found, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !found || len(conditions) == 0 {
		return ""
	}

	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok {
			continue
		}
		condType, _ := cond["type"].(string)
		if condType != conditionType {
			continue
		}
		condStatus, _ := cond["status"].(string)
		reason, _ := cond["reason"].(string)
		return conditionStatusText(conditionType, condStatus, reason)
	}
	return ""
}
