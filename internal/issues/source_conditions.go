package issues

import (
	"fmt"
	"log"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/logsafe"
	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/kagent"
	"github.com/skyhook-io/radar/pkg/kargo"
	"github.com/skyhook-io/radar/pkg/longhorn"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/rook"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// detectGenericCRDIssues walks every watched dynamic CRD and emits a
// warning Issue for each object that has a False Ready/Available/etc.
// condition. Skips kinds owned by curated checkers (Cluster API today)
// to avoid double-reporting.
//
// When f.Kinds is non-empty (e.g. summaryContext building a per-resource
// issue index for a list_resources call on a single kind), GVRs whose
// kind isn't in the filter are skipped BEFORE the ListDynamic call —
// without this gate, a pods-only request still scanned every watched
// CRD up front and applyFilters discarded the rows afterward. Kind
// comparison mirrors applyFilters: lowercase for case-insensitive
// match against the user's filter (which itself is canonicalized to
// the singular form upstream).
//
// Reads that could not give a complete answer are recorded in unchecked: a
// list error, a kind whose cache is still loading, and CRD discovery still
// running (so kinds it will watch aren't watched yet).
func detectGenericCRDIssues(p Provider, f Filters, ownedSubjects map[string]bool, found []Issue, unchecked *uncheckedSet) []Issue {
	syncs, _ := p.(dynamicReadinessProvider)
	// A kind filter can't say whether a requested kind is a CRD discovery
	// hasn't reached yet, so only an unfiltered request reports discovery.
	if syncs != nil && len(f.Kinds) == 0 && syncs.crdDiscoveryPending() {
		unchecked.add(issuesapi.UncheckedSourceCustomResources, issuesapi.UncheckedReasonSyncPending, issuesapi.UncheckedKind{})
	}
	gvrs := p.WatchedDynamic()
	if len(gvrs) == 0 {
		return nil
	}
	wantKind := map[string]bool{}
	for _, k := range f.Kinds {
		wantKind[strings.ToLower(k)] = true
	}
	// A rejected run is reported on the unavailable location that caused it.
	// A kind filter on either side must collect both kinds of runs and their location.
	wantVeleroRejections := wantKind["backup"] || wantKind["restore"] || wantKind["backupstoragelocation"]
	wantVeleroReadings := len(wantKind) == 0 || wantKind["schedule"] || wantKind["deployment"] || wantKind["backupstoragelocation"]
	veleroInputs := map[string]bool{
		"BackupStorageLocation": wantVeleroReadings || wantVeleroRejections,
		"Backup":                wantVeleroRejections,
		"Restore":               wantVeleroRejections,
	}
	// A Certificate's issue covers its request, order and challenges, and
	// matches a filter on their kinds.
	wantCertificateAttempt := wantKind["certificaterequest"] || wantKind["order"] || wantKind["challenge"]
	var out []Issue
	for _, gvr := range gvrs {
		kind := p.KindForGVR(gvr)
		if kind == "" {
			continue
		}
		if isCuratedCRDKind(gvr.Group, kind) {
			continue
		}
		// applyFilters runs after Compose returns — but on hot paths that
		// pin a single kind (summaryContext per-row index), routing the
		// kind filter through here skips the per-GVR ListDynamic call
		// entirely. Match in lowercase (same as applyFilters) so
		// "Pod"/"pod" and CRD-typed "MyResource"/"myresource" both
		// compare equal.
		kagentImpactInput := gvr.Group == kagent.Group && wantKind["agent"] && (kind == kagent.KindModelConfig || kind == kagent.KindRemoteMCPServer)
		profileInput := f.Grouped && gvr.Group == sveltos.ConfigGroup && kind == "ClusterSummary" && (wantKind["clusterprofile"] || wantKind["profile"])
		// A Kargo Promotion's finding is read off its Stage.
		kargoPromotionInput := gvr.Group == kargo.Group && kind == kargo.KindStage && wantKind["promotion"]
		if len(wantKind) > 0 && !wantKind[strings.ToLower(kind)] && !(gvr.Group == VeleroGroup && veleroInputs[kind]) && !kagentImpactInput && !profileInput && !kargoPromotionInput && !(wantCertificateAttempt && gvr.Group == configrefs.CertManagerGroup && kind == "Certificate") {
			continue
		}
		clusterScoped, _, _ := classifyDynamicScope(p, gvr, kind)
		if clusterScoped && len(f.Namespaces) > 0 {
			continue
		}
		if clusterScoped && f.CanReadClusterScoped != nil && !f.CanReadClusterScoped(kind, gvr.Group) {
			continue
		}
		// Gather candidate objects RBAC-safely:
		//  - cluster-scoped CRD → one cluster-wide list (already access-gated above).
		//  - namespaced CRD with an explicit namespace set → list each (the set is
		//    auth-filtered upstream by the handler).
		//  - namespaced CRD with NO namespace set → the caller is cluster-wide
		//    authorized (restricted users always have their set injected), so union
		//    across every watched scope. A plain ListDynamicReadOnly(gvr,"") would read only
		//    a cluster-wide informer and silently miss namespace-scoped ones.
		var items []*unstructured.Unstructured
		uncheckedKind := issuesapi.UncheckedKind{Group: gvr.Group, Kind: kind}
		var readScope []string // nil = every watched scope
		switch {
		case clusterScoped:
			readScope = []string{""}
			its, err := p.ListDynamicReadOnly(gvr, "")
			if err != nil {
				log.Printf("[issues] Failed to list %s (%s): %s", logsafe.Sanitize(gvr.Resource), logsafe.Sanitize(gvr.Group), logsafe.Sanitize(err.Error()))
				unchecked.add(issuesapi.UncheckedSourceCustomResources, issuesapi.UncheckedReasonReadFailed, uncheckedKind)
				continue
			}
			items = its
		case len(f.Namespaces) > 0:
			readScope = f.Namespaces
			for _, ns := range f.Namespaces {
				its, err := p.ListDynamicReadOnly(gvr, ns)
				if err != nil {
					log.Printf("[issues] Failed to list %s (%s) in %s: %s", logsafe.Sanitize(gvr.Resource), logsafe.Sanitize(gvr.Group), logsafe.Sanitize(ns), logsafe.Sanitize(err.Error()))
					unchecked.add(issuesapi.UncheckedSourceCustomResources, issuesapi.UncheckedReasonReadFailed, uncheckedKind)
					continue
				}
				items = append(items, its...)
			}
		default:
			its, err := p.ListDynamicAllNamespacesReadOnly(gvr)
			if err != nil {
				log.Printf("[issues] Failed to list %s (%s) across namespaces: %s", logsafe.Sanitize(gvr.Resource), logsafe.Sanitize(gvr.Group), logsafe.Sanitize(err.Error()))
				unchecked.add(issuesapi.UncheckedSourceCustomResources, issuesapi.UncheckedReasonReadFailed, uncheckedKind)
				continue
			}
			items = its
		}
		// A Stage's findings are also about the namespaces its Argo CD
		// Applications deploy to.
		if gvr.Group == kargo.Group && kind == kargo.KindStage && len(f.Namespaces) > 0 {
			gap := func(kind issuesapi.UncheckedKind, reason issuesapi.UncheckedReason) {
				unchecked.add(issuesapi.UncheckedSourceCustomResources, reason, kind)
			}
			for _, via := range kargoStagesDeployingTo(p, gvr, f.Namespaces, gap) {
				out = append(out, via.issues(gvr)...)
			}
		}
		// Checked after the list, which may have just started an informer
		// for a namespace no one had read before.
		if syncs != nil {
			if reason := syncs.dynamicSyncGap(gvr, readScope); reason != "" {
				unchecked.add(issuesapi.UncheckedSourceCustomResources, reason, uncheckedKind)
			}
		}
		// Velero is handled at list level, not per object: none of its CRDs
		// carry status.conditions (so the loop below would find nothing), and
		// backup supersession is a property of the series, not of one object.
		if gvr.Group == VeleroGroup {
			out = append(out, detectVeleroIssues(gvr, kind, items, ownedSubjects)...)
			// Every installation has a storage location, so its list is where
			// the server, its schedules and its validation are read together.
			if kind == "BackupStorageLocation" && wantVeleroReadings {
				out = append(out, detectVeleroReadingIssues(p, gvr, items, time.Now())...)
			}
			continue
		}
		// A Longhorn Volume carries no failing condition for faulted or
		// degraded: its robustness says it, so the Volume is read here.
		if gvr.Group == longhorn.Group && kind == "Volume" {
			out = append(out, detectLonghornVolumeIssues(gvr, kind, items)...)
		}
		// Every MetalLB speaker reports the same rejection, so it is read per list.
		if gvr.Group == MetalLBGroup && kind == "ConfigurationState" {
			out = append(out, MetalLBConfigurationIssues(gvr, items, ownedSubjects)...)
			continue
		}
		// A schedule's outcome is read against the cluster's backups, so it is
		// evaluated per namespace over the Cluster list, not per object.
		if gvr.Group == cnpgGroup && kind == "Cluster" {
			out = append(out, detectCNPGScheduledRunIssues(p, gvr, items, time.Now())...)
			out = append(out, detectCNPGInstanceObservationIssues(p, gvr, items)...)
		}
		if gvr.Group == cnpgGroup && kind == "ScheduledBackup" {
			out = append(out, detectCNPGScheduleDestinationIssues(p, gvr, items)...)
		}
		if gvr.Group == agentSandboxExtensionsGroup && kind == "SandboxWarmPool" {
			out = append(out, detectWarmPoolTemplateMissing(p, gvr, items)...)
		}
		// Why a Certificate isn't issued is recorded on the objects of its
		// issuance attempt, so it is read with them.
		if gvr.Group == configrefs.CertManagerGroup && kind == "Certificate" {
			out = append(out, detectCertificateIssues(p, f, gvr, items, found, time.Now())...)
			continue
		}

		for _, u := range items {
			if gvr.Group == "" && kind == "Pod" {
				phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
				if phase == "Succeeded" {
					continue
				}
			}
			// Unmanaged collectors retain their last condition while the operator
			// deliberately stops reconciling; it is not a current managed failure.
			if gvr.Group == "opentelemetry.io" && kind == "OpenTelemetryCollector" {
				management, _, _ := unstructured.NestedString(u.Object, "spec", "managementState")
				if management == "unmanaged" {
					continue
				}
			}
			if gvr.Group == "kafka.strimzi.io" && kind == "KafkaConnector" {
				out = append(out, StrimziConnectorIssues(gvr, u)...)
				continue
			}
			if gvr.Group == strimziGroup && strimziReportsNotReady(kind) {
				found := StrimziNotReadyIssues(gvr, u)
				out = append(out, found...)
				if len(found) > 0 {
					continue
				}
			}
			if gvr.Group == VolumeSnapshotGroup && kind == "VolumeSnapshot" {
				out = append(out, VolumeSnapshotIssues(gvr, u)...)
				continue
			}
			if gvr.Group == rook.Group && kind == "CephCluster" {
				out = append(out, RookCephClusterIssues(gvr, u, time.Now())...)
				continue
			}
			if gvr.Group == rook.Group && kind == "CephBlockPool" {
				out = append(out, RookCephBlockPoolIssues(gvr, u)...)
				continue
			}
			if sveltos.IsWatchedResource(gvr.Group, gvr.Resource) {
				if iss := sveltosIssue(gvr, kind, u); iss != nil {
					out = append(out, *iss)
				}
				continue
			}
			if ownedSubjects[resourceKey(gvr.Group, kind, u.GetNamespace(), u.GetName())] {
				continue
			}
			// A Stage's failed promotion and verification are its own findings;
			// the generic walk still reads its other conditions.
			kargoStage := gvr.Group == kargo.Group && kind == kargo.KindStage
			if kargoStage {
				out = append(out, KargoStageIssues(gvr, u)...)
			}
			if curated := detectCuratedConditionIssues(gvr, kind, u); len(curated) > 0 {
				out = append(out, curated...)
				continue
			}
			// An empty curated result means "nothing to say", not "handled", so
			// the generic walk below still runs. A curated detector that stays
			// silent ON PURPOSE — because the object is mid-operation and its
			// False Ready is expected — has to say so explicitly, or the noise
			// it just suppressed comes straight back through the generic path.
			if cnpgSuppressesGenericConditions(gvr.Group, kind, u) || agentSandboxSuppressesGenericConditions(gvr.Group, kind, u) || kagentSuppressesGenericConditions(gvr.Group, kind) || leaderWorkerSetSuppressesGenericConditions(gvr.Group, kind, u, time.Now()) {
				continue
			}
			condTypes := conditions.DefaultFalseConditionTypes
			if gvr.Group == "serving.kserve.io" && gvr.Version == "v1beta1" && kind == "InferenceService" {
				condTypes = append(slices.Clone(condTypes), "PredictorReady", "TransformerReady", "ExplainerReady", "CanaryPredictorReady")
				stopped, _ := conditions.Find(u, "Stopped")
				if strings.EqualFold(u.GetAnnotations()["serving.kserve.io/stop"], "true") && stopped.Status == "True" {
					// Skip only acknowledged stop conditions; independent component failures remain actionable.
					condTypes = slices.DeleteFunc(condTypes, func(condType string) bool {
						if condType != "Ready" && condType != "PredictorReady" && condType != "TransformerReady" && condType != "ExplainerReady" && condType != "CanaryPredictorReady" {
							return false
						}
						condition, _ := conditions.Find(u, condType)
						return condition.Status == "False" && condition.Reason == "Stopped"
					})
				}
			}
			if kargoStage {
				condTypes = kargoGenericConditionTypes(u, condTypes)
			}
			var condition conditions.FalseCondition
			var ok bool
			if gvr.Group == "serving.kserve.io" && (gvr.Version == "v1alpha1" || gvr.Version == "v1alpha2") && kind == "LLMInferenceService" {
				condition, ok = findLLMInferenceServiceCondition(u, condTypes)
			} else if len(condTypes) > 0 {
				condition, ok = findActionableCondition(u, condTypes...)
			}
			failingStatus := "False"
			// The Strimzi detector already judged NotReady, skipping paused and stale status.
			if !ok && gvr.Group != strimziGroup {
				failingStatus = "True"
				condition, ok = findActionableConditionWithStatus(u, failingStatus, conditions.DefaultTrueConditionTypes...)
			}
			if !ok {
				if gvr.Group == "external-secrets.io" && kind == "ExternalSecret" && (gvr.Version == "v1" || gvr.Version == "v1beta1") {
					if issue, overdue := externalSecretRefreshIssue(u, time.Now()); overdue {
						out = append(out, issue)
					}
				}
				continue
			}
			condType, reason, msg := condition.Type, condition.Reason, condition.Message
			severity := SeverityWarning
			if s, ok := agentSandboxFailedSeverity(gvr.Group, kind, u); ok {
				severity = s
			}
			issReason := condTypeReason(condType, reason)
			if reason == "" {
				issReason = condType + "=" + failingStatus
			}
			issMsg := msg
			// issueTransition anchors FirstSeen/LastSeen; timingTransition gates issue_timing.
			// They start identical (FindFalseCondition's result) and only diverge
			// when a curated override below carries no usable timestamp.
			issueTransition, issueTransitionKnown := condition.LastTransitionTime, condition.HasLastTransitionTime
			timingTransition, timingTransitionKnown := condition.LastTransitionTime, condition.HasLastTransitionTime
			// Argo Rollout: FindFalseCondition picks Healthy=False/RolloutHealthy
			// first (Healthy precedes Available in the Rollout's condition list),
			// which reads as "healthy" and buries the real cause. When a
			// definitive failure condition is present, surface it as critical and
			// use that specific condition's LTT for BOTH first_seen and issue_timing —
			// not the generic Healthy condition. If the override has no LTT
			// (s==0), omit issue_timing rather than borrowing the Healthy timestamp —
			// but KEEP the generic condition's age anchor for FirstSeen: resetting
			// it to compose-time would make a long-broken rollout look newly broken
			// and jump the queue on every poll.
			if kind == "Rollout" && strings.Contains(strings.ToLower(gvr.Group), "argoproj.io") {
				if r, m, transition, transitionKnown, found := argoRolloutFailure(u); found {
					issReason, issMsg, severity = r, m, SeverityCritical
					timingTransition, timingTransitionKnown = transition, transitionKnown
					if transitionKnown {
						issueTransition, issueTransitionKnown = transition, true
					}
				}
			}
			now := time.Now()
			firstSeen, lastSeen, onsetUnknown := conditionIssueTimes(now, issueTransition, issueTransitionKnown)
			// IssueTiming: only compute when we have a real condition timestamp.
			// Without a parsed transition timestamp, computing issue_timing from
			// observation time would falsely classify old resources as regressions.
			var timingR k8s.IssueTimingResult
			if timingTransitionKnown {
				timingR = k8s.IssueTimingFromConditionLTT(timingTransition, u.GetCreationTimestamp().Time, "condition")
			}
			iss := Issue{
				Severity:          severity,
				Source:            SourceCondition,
				Kind:              kind,
				Group:             gvr.Group,
				Namespace:         u.GetNamespace(),
				Name:              u.GetName(),
				Reason:            issReason,
				Message:           issMsg,
				FirstSeen:         firstSeen,
				OnsetUnknown:      onsetUnknown,
				ResourceCreatedAt: u.GetCreationTimestamp().Time,
				LastSeen:          lastSeen,
				Count:             1,
				IssueTiming:       timingR.IssueTiming,
				IssueTimingBasis:  timingR.Basis,
			}
			if gvr.Group == kargo.Group && u.GetNamespace() != "" {
				iss.RequiredReads = kargoEvidence(gvr, u.GetNamespace())
			}
			classifyIssue(&iss)
			enrichIdentity(&iss)
			out = append(out, iss)
		}
	}
	return enrichKagentImpact(foldVeleroLocationRejections(out), p, f)
}

func detectCuratedConditionIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	switch gvr.Group {
	case "flagger.app":
		if kind == "Canary" {
			return detectFlaggerCanaryIssues(gvr, u)
		}
	case "upgrade.cattle.io":
		if kind == "Plan" {
			return detectUpgradePlanIssues(gvr, u)
		}
	case "gateway.networking.k8s.io":
		return detectGatewayConditionIssues(gvr, kind, u)
	case configrefs.InferenceExtensionGroup, configrefs.InferenceExtensionAlphaGroup:
		if kind == "InferencePool" {
			return detectInferencePoolParentIssues(gvr, kind, u)
		}
	case "leaderworkerset.x-k8s.io":
		if kind == "LeaderWorkerSet" {
			return detectLeaderWorkerSetStalledRollout(gvr, kind, u, time.Now())
		}
	case "apiregistration.k8s.io":
		if kind == "APIService" {
			return detectObjectConditionIssues(gvr, kind, u, SeverityCritical, "Available")
		}
	case "apiextensions.k8s.io":
		if kind == "CustomResourceDefinition" {
			return detectObjectConditionIssues(gvr, kind, u, SeverityCritical, "Established", "NamesAccepted")
		}
	case "postgresql.cnpg.io":
		return detectCNPGIssues(gvr, kind, u)
	case agentSandboxGroup:
		if out := detectSandboxSuspensionBlocked(gvr, kind, u); len(out) > 0 {
			return out
		}
		return detectAgentSandboxNotReported(gvr, kind, u, time.Now())
	case agentSandboxExtensionsGroup:
		return detectAgentSandboxNotReported(gvr, kind, u, time.Now())
	case substrateGroup:
		if kind == "WorkerPool" {
			return detectWorkerPoolIssues(gvr, kind, u)
		}
	case kagent.Group:
		return detectKagentIssues(gvr, kind, u, time.Now())
	}
	return nil
}

func detectGatewayConditionIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	switch kind {
	case "GatewayClass":
		return detectObjectConditionIssues(gvr, kind, u, SeverityWarning, "Accepted", "Programmed")
	case "Gateway":
		gwCond, hasGWCond := findActionableCondition(u, "Accepted", "Programmed")
		var out []Issue
		var gwProg *gatewayProgrammedIssue
		if hasGWCond {
			out = append(out, newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), SeverityWarning, condTypeReason(gwCond.Type, gwCond.Reason), gwCond.Message, gwCond.LastTransitionTime, gwCond.HasLastTransitionTime, "", u.GetCreationTimestamp().Time))
			isStale := u.GetGeneration() > 0 && gwCond.ObservedGeneration > 0 && gwCond.ObservedGeneration < u.GetGeneration()
			if gwCond.Type == "Programmed" && !isStale && gwCond.Reason != "" {
				gwProg = &gatewayProgrammedIssue{reason: gwCond.Reason, message: gwCond.Message}
			}
		}
		return append(out, detectGatewayListenerIssues(gvr, kind, u, gwProg)...)
	case "HTTPRoute", "GRPCRoute", "TCPRoute", "TLSRoute", "UDPRoute":
		return detectGatewayRouteParentIssues(gvr, kind, u)
	default:
		return nil
	}
}

// gatewayProgrammedIssue records a current Gateway-level Programmed=False
// issue so identical listener-level Programmed=False conditions aren't repeated.
type gatewayProgrammedIssue struct {
	reason, message string
}

// gatewayListenerFailures are the listener conditions that mean the listener
// does not serve as written, in cause-first order, with the failing status.
// A Gateway stays Accepted and Programmed while some of its listeners fail.
var gatewayListenerFailures = []struct{ condType, status string }{
	{"Conflicted", "True"}, {"ResolvedRefs", "False"}, {"Accepted", "False"}, {"Programmed", "False"},
}

// detectGatewayListenerIssues raises one issue per (condition, reason) across a
// Gateway's failing listeners, naming the listeners, the same way route parents
// collapse. Whether a listener is failing mirrors k8s-ui's isListenerFailing
// (Conflicted=True, Accepted=False, Programmed=False, or ResolvedRefs=False
// when neither Accepted nor Programmed is reported for the current generation).
// Each failing listener contributes only its first failing condition, so a bad
// certificate is reported once, not again as Programmed=False. Listener
// Programmed=False is skipped when the Gateway already emitted a current
// Programmed=False with the same reason and no distinct listener detail.
func detectGatewayListenerIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, gwProg *gatewayProgrammedIssue) []Issue {
	listeners, _, _ := unstructured.NestedSlice(u.Object, "status", "listeners")
	generation := u.GetGeneration()
	declared := map[string]bool{}
	specListeners, _, _ := unstructured.NestedSlice(u.Object, "spec", "listeners")
	for _, l := range specListeners {
		if lm, ok := l.(map[string]any); ok {
			name, _ := lm["name"].(string)
			declared[name] = true
		}
	}
	type group struct {
		condType, failingStatus, reason string
		members                         []gwListenerCond
	}
	groups := map[string]*group{}
	var order []string
	for _, l := range listeners {
		lm, ok := l.(map[string]any)
		if !ok {
			continue
		}
		section, _ := lm["name"].(string)
		if !declared[section] {
			// Status left behind for a listener the spec no longer declares.
			continue
		}
		conds, _ := lm["conditions"].([]any)
		byType := map[string]map[string]any{}
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok || gatewayConditionOlderThan(cm, generation) {
				continue
			}
			t, _ := cm["type"].(string)
			byType[t] = cm
		}
		isFailed := func(condType string) bool {
			cm := byType[condType]
			if cm == nil {
				return false
			}
			status, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			return status == "False" && reason != "Pending"
		}
		conflicted := byType["Conflicted"] != nil && byType["Conflicted"]["status"] == "True"
		_, hasAccepted := byType["Accepted"]
		_, hasProgrammed := byType["Programmed"]
		if !conflicted && !isFailed("Accepted") && !isFailed("Programmed") && (hasAccepted || hasProgrammed || !isFailed("ResolvedRefs")) {
			continue
		}
		for _, f := range gatewayListenerFailures {
			cm := byType[f.condType]
			if cm == nil {
				continue
			}
			if status, _ := cm["status"].(string); status != f.status {
				continue
			}
			reason, _ := cm["reason"].(string)
			if f.status == "False" && reason == "Pending" {
				continue
			}
			msg, _ := cm["message"].(string)
			if f.condType == "Programmed" && gwProg != nil && reason == gwProg.reason && (msg == "" || msg == gwProg.message) {
				break
			}
			key := f.condType + "\x00" + reason
			g := groups[key]
			if g == nil {
				g = &group{condType: f.condType, failingStatus: f.status, reason: reason}
				groups[key] = g
				order = append(order, key)
			}
			at, known := conditionTransitionTime(cm)
			g.members = append(g.members, gwListenerCond{section: section, msg: msg, transitionAt: at, transitionKnown: known})
			break
		}
	}
	var out []Issue
	for _, key := range order {
		g := groups[key]
		sort.SliceStable(g.members, func(i, j int) bool { return g.members[i].section < g.members[j].section })
		issueReason := condTypeReason(g.condType, g.reason)
		if g.reason == "" {
			issueReason = g.condType + "=" + g.failingStatus
		}
		out = append(out, newGroupedConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), issueReason, strings.TrimSpace(gatewayRouteMessage("", g.members)), g.members, "listener:"+g.condType+":"+g.reason, u.GetCreationTimestamp().Time))
	}
	return out
}

// newGroupedConditionIssue raises one issue for listeners sharing a failure.
// first_seen anchors on the OLDEST listener transition: a later listener
// joining the same fault doesn't make it a new problem. Members without a
// usable transition make the onset partial, never exact.
func newGroupedConditionIssue(gvr schema.GroupVersionResource, kind, ns, name, reason, message string, members []gwListenerCond, fp string, createdAt time.Time) Issue {
	now := time.Now()
	var oldest time.Time
	known, unknown := 0, 0
	for _, m := range members {
		if !m.transitionKnown || m.transitionAt.IsZero() || m.transitionAt.After(now) {
			unknown++
			continue
		}
		known++
		if oldest.IsZero() || m.transitionAt.Before(oldest) {
			oldest = m.transitionAt
		}
	}
	issue := newConditionIssue(gvr, kind, ns, name, SeverityWarning, reason, message, oldest, !oldest.IsZero(), fp, createdAt)
	if unknown > 0 && len(members) > 1 {
		issue.OnsetCoverage = &issuesapi.OnsetCoverage{Known: known, Unknown: unknown}
	}
	if known > 0 && unknown > 0 {
		issue.IssueTiming = ""
		issue.IssueTimingBasis = ""
	}
	return issue
}

// gatewayConditionOlderThan reports a condition recorded for an earlier
// generation. A missing or zero observedGeneration counts as current.
func gatewayConditionOlderThan(cond map[string]any, generation int64) bool {
	if generation <= 0 {
		return false
	}
	switch v := cond["observedGeneration"].(type) {
	case int64:
		return v > 0 && v < generation
	case float64:
		return int64(v) > 0 && int64(v) < generation
	default:
		return false
	}
}

// lwsRolloutGraceWindow bounds how long a LeaderWorkerSet may stay
// Available=False while Progressing=True or UpdateInProgress=True before
// Radar surfaces an outage Issue. Upstream LeaderWorkerSet has no progress
// deadline and keeps Progressing=True indefinitely whenever readyReplicas <
// spec.replicas, so unbounded suppression would hide real stuck outages.
const lwsRolloutGraceWindow = 15 * time.Minute

// detectLeaderWorkerSetStalledRollout surfaces an actionable Issue when a
// LeaderWorkerSet stays in Progressing=True or UpdateInProgress=True beyond
// lwsRolloutGraceWindow while not Available=True. Upstream LWS omits zero
// updatedReplicas (omitempty), counts burst/surge groups in aggregate ready and
// updated totals while excluding them from completion checks, and may omit
// Available=False on a first rollout or flip Available=False in place with a
// stale AllGroupsReady message.
func detectLeaderWorkerSetStalledRollout(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) []Issue {
	desired, hasDesired, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
	if !hasDesired {
		desired = 1
	}
	if desired <= 0 {
		return nil
	}
	ready, _, _ := unstructured.NestedInt64(u.Object, "status", "readyReplicas")
	updated, _, _ := unstructured.NestedInt64(u.Object, "status", "updatedReplicas")
	conds, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	if !found {
		return nil
	}
	for _, raw := range conds {
		if cm, ok := raw.(map[string]any); ok {
			if ct, _ := cm["type"].(string); ct == "Available" {
				if cs, _ := cm["status"].(string); cs == "True" {
					return nil
				}
			}
		}
	}
	for _, raw := range conds {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ct, _ := cm["type"].(string)
		cs, _ := cm["status"].(string)
		if (ct != "Progressing" && ct != "UpdateInProgress") || cs != "True" {
			continue
		}
		ltt, known := conditionTransitionTime(cm)
		if !known || ltt.IsZero() {
			continue
		}
		elapsed := now.Sub(ltt)
		if elapsed < lwsRolloutGraceWindow {
			continue
		}
		mins := int(elapsed.Minutes())
		var msg string
		switch {
		case ready < desired:
			msg = fmt.Sprintf("LeaderWorkerSet not fully ready after %dm: %d/%d groups ready", mins, ready, desired)
		case updated < desired:
			msg = fmt.Sprintf("LeaderWorkerSet update still in progress after %dm: %d/%d groups updated (%d/%d ready)", mins, updated, desired, ready, desired)
		default:
			msg = fmt.Sprintf("LeaderWorkerSet rollout still in progress after %dm: controller has not reported it Available (%d ready, %d updated, %d desired)", mins, ready, updated, desired)
		}
		return []Issue{newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), SeverityWarning, "RolloutIncomplete", msg, ltt, true, "RolloutIncomplete", u.GetCreationTimestamp().Time)}
	}
	return nil
}

// leaderWorkerSetSuppressesGenericConditions keeps generic Available=False
// detection from firing while Progressing=True or UpdateInProgress=True (where
// detectLeaderWorkerSetStalledRollout owns incomplete-rollout reporting and
// avoids upstream's stale in-place "AllGroupsReady" message).
func leaderWorkerSetSuppressesGenericConditions(group, kind string, u *unstructured.Unstructured, _ time.Time) bool {
	if group != "leaderworkerset.x-k8s.io" || kind != "LeaderWorkerSet" {
		return false
	}
	conds, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	if !found {
		return false
	}
	for _, raw := range conds {
		cm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		ct, _ := cm["type"].(string)
		cs, _ := cm["status"].(string)
		if (ct == "Progressing" || ct == "UpdateInProgress") && cs == "True" {
			return true
		}
	}
	return false
}

// detectInferencePoolParentIssues extracts failing Accepted/ResolvedRefs
// conditions from InferencePool status.parents[] (v1) or status.parent[]
// (v1alpha2), skipping the v1alpha2 synthetic {kind: Status, name: default}
// or unnamed parentRef placeholder.
func detectInferencePoolParentIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	parents, found, _ := unstructured.NestedSlice(u.Object, "status", "parents")
	if !found {
		parents, found, _ = unstructured.NestedSlice(u.Object, "status", "parent")
	}
	if !found || len(parents) == 0 {
		return nil
	}

	ns, name, createdAt := u.GetNamespace(), u.GetName(), u.GetCreationTimestamp().Time
	seen := map[string]struct{}{}
	var out []Issue
	for _, parent := range parents {
		pm, ok := parent.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := pm["parentRef"].(map[string]any)
		refName, _ := ref["name"].(string)
		refKind, _ := ref["kind"].(string)
		refGroup, _ := ref["group"].(string)
		if refName == "" || (refKind == "Status" && refName == "default") {
			continue
		}
		if refKind == "" {
			refKind = "Gateway"
		}
		refNS, _ := ref["namespace"].(string)
		parentName := refName
		if refNS != "" && refNS != ns {
			parentName = refNS + "/" + refName
		}
		parentKey := refGroup + "/" + refKind + "/" + parentName
		conds, _ := pm["conditions"].([]any)
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			condType, _ := cm["type"].(string)
			if condType != "Accepted" && condType != "ResolvedRefs" {
				continue
			}
			if status, _ := cm["status"].(string); status != "False" {
				continue
			}
			reason, _ := cm["reason"].(string)
			if conditions.IsInProgressForIssues(reason) {
				continue
			}
			key := condType + "\x00" + reason + "\x00" + parentKey
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			msg, _ := cm["message"].(string)
			if msg != "" {
				msg = fmt.Sprintf("%s %s: %s", refKind, parentName, msg)
			} else {
				msg = fmt.Sprintf("%s %s reported %s=False", refKind, parentName, condType)
			}
			transitionAt, transitionKnown := conditionTransitionTime(cm)
			fingerprint := parentKey + "/" + condType
			out = append(out, newConditionIssue(gvr, kind, ns, name, SeverityWarning, condTypeReason(condType, reason), msg, transitionAt, transitionKnown, fingerprint, createdAt))
		}
	}
	return out
}
func detectObjectConditionIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, severity Severity, condTypes ...string) []Issue {
	condition, ok := findActionableCondition(u, condTypes...)
	if !ok {
		return nil
	}
	return []Issue{newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), severity, condTypeReason(condition.Type, condition.Reason), condition.Message, condition.LastTransitionTime, condition.HasLastTransitionTime, "", u.GetCreationTimestamp().Time)}
}

func findActionableCondition(u *unstructured.Unstructured, condTypes ...string) (conditions.FalseCondition, bool) {
	if len(condTypes) == 0 {
		condTypes = conditions.DefaultFalseConditionTypes
	}
	return findActionableConditionWithStatus(u, "False", condTypes...)
}

// findActionableConditionWithStatus is findActionableCondition for condition
// types that report a failure with the given status.
func findActionableConditionWithStatus(u *unstructured.Unstructured, failingStatus string, condTypes ...string) (conditions.FalseCondition, bool) {
	now := time.Now()
	// Spec edits do not prove recovery. Keep older failures as a qualified fallback.
	var stale, deleting conditions.FalseCondition
	hasStale, hasDeletingFallback := false, false
	for len(condTypes) > 0 {
		condition, found := conditions.FindConditionWithStatus(u, failingStatus, condTypes...)
		if !found {
			break
		}
		current, _ := conditions.Find(u, condition.Type)
		paused := condition.Type == "Synced" && condition.Reason == "ReconcilePaused" && u.GetAnnotations()["crossplane.io/paused"] == "true"
		completed := conditions.IsCompletedReadiness(u, condition.Type, condition.Reason)
		if current.Status == failingStatus && !paused && !completed && !isTransientCRDCondition(u, condition.Reason) {
			isDeleting := condition.Type == "Ready" && condition.Reason == "Deleting"
			deletion := u.GetDeletionTimestamp()
			expectedDeletion := false
			if isDeleting && deletion != nil && !deletion.IsZero() {
				age := now.Sub(deletion.Time)
				expectedDeletion = age >= -health.NodeRemovalWarningAfter && age < health.NodeRemovalWarningAfter
			}
			if !expectedDeletion {
				isStale := u.GetGeneration() > 0 && condition.ObservedGeneration > 0 && condition.ObservedGeneration < u.GetGeneration()
				if isStale {
					condition.Message = strings.TrimSpace(fmt.Sprintf("Condition was last reported for generation %d; current resource generation is %d. %s", condition.ObservedGeneration, u.GetGeneration(), condition.Message))
				}
				switch {
				case isDeleting:
					// A specific failure is more actionable than the deletion summary.
					deleting, hasDeletingFallback = condition, true
				case !isStale:
					return condition, true
				case !hasStale:
					stale, hasStale = condition, true
				}
			}
		}
		// Skip the whole type so an older representation cannot revive an expected condition.
		condTypes = slices.DeleteFunc(slices.Clone(condTypes), func(candidateType string) bool { return candidateType == condition.Type })
	}
	if hasStale {
		return stale, true
	}
	return deleting, hasDeletingFallback
}

// gwListenerCond is one listener's failing condition within a gateway group.
type gwListenerCond struct {
	section, msg    string
	transitionAt    time.Time
	transitionKnown bool
}

func detectGatewayRouteParentIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	parents, found, _ := unstructured.NestedSlice(u.Object, "status", "parents")
	if !found {
		return nil
	}

	// A route can attach to several listeners of one Gateway — an unscoped
	// parentRef the controller expands per listener, or explicit per-listener
	// parentRefs (sectionName). The Gateway API reports acceptance PER LISTENER, so
	// a single fault (e.g. a hostname matching no listener) surfaces as the same
	// condition on every listener. Collapse those into ONE gateway-level issue
	// keyed on (condType, reason, gateway); listeners failing for genuinely
	// different reasons still get their own row. The key deliberately omits the
	// listener: the row's identity must not flip as listeners join or leave the
	// same fault, or acknowledgement/history would be lost and duplicate alerts
	// would fire.
	type routeGroup struct {
		condType, reason, gwLabel, gwKey string
		members                          []gwListenerCond
	}
	groups := map[string]*routeGroup{}
	var order []string

	// A controller can leave a status.parents entry behind after its parent was
	// removed from spec.parentRefs; that stale entry must not raise a warning
	// while the route's current parent is healthy. Keep only status entries that
	// still describe a parent the route attaches to (see gatewayStatusParentMatch).
	routeNS := u.GetNamespace()
	specParents, _, _ := unstructured.NestedSlice(u.Object, "spec", "parentRefs")
	attachedByDefault := routeUsesDefaultGateways(u)
	generation := u.GetGeneration()

	for _, parent := range parents {
		pm, ok := parent.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := pm["parentRef"].(map[string]any)
		match := gatewayStatusParentMatch(ref, specParents, routeNS, attachedByDefault)
		if match == gatewayParentIgnored {
			continue
		}
		gwLabel, gwKey, section := gatewayParentRef(pm)
		conds, _ := pm["conditions"].([]any)
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			condType, _ := cm["type"].(string)
			if condType != "Accepted" && condType != "ResolvedRefs" && condType != "Programmed" {
				continue
			}
			if status, _ := cm["status"].(string); status != "False" {
				continue
			}
			reason, _ := cm["reason"].(string)
			if conditions.IsInProgressForIssues(reason) {
				continue
			}
			if match == gatewayParentCurrentConditions && !gatewayConditionObservedAt(cm, generation) {
				continue
			}
			msg, _ := cm["message"].(string)
			gk := condType + "\x00" + reason + "\x00" + gwKey
			g := groups[gk]
			if g == nil {
				g = &routeGroup{condType: condType, reason: reason, gwLabel: gwLabel, gwKey: gwKey}
				groups[gk] = g
				order = append(order, gk)
			}
			transitionAt, transitionKnown := conditionTransitionTime(cm)
			g.members = append(g.members, gwListenerCond{section: section, msg: msg, transitionAt: transitionAt, transitionKnown: transitionKnown})
		}
	}

	ns, name, createdAt := u.GetNamespace(), u.GetName(), u.GetCreationTimestamp().Time
	var out []Issue
	for _, gk := range order {
		g := groups[gk]
		// Stable output regardless of the order listeners appear in status.parents.
		sort.SliceStable(g.members, func(i, j int) bool { return g.members[i].section < g.members[j].section })
		fp := g.condType + ":" + g.gwKey + ":" + g.reason
		issue := newGroupedConditionIssue(gvr, kind, ns, name, condTypeReason(g.condType, g.reason), gatewayRouteMessage(g.gwLabel, g.members), g.members, fp, createdAt)
		out = append(out, issue)
	}
	return out
}

type gatewayParentMatch int

const (
	gatewayParentIgnored gatewayParentMatch = iota
	gatewayParentAllConditions
	// Only conditions observed at the route's current generation count.
	gatewayParentCurrentConditions
)

// gatewayStatusParentMatch reports whether a route's status.parents entry still
// describes a parent the route attaches to, and which of its conditions count.
//
// A parent matching a current spec.parentRef exactly counts with all its
// conditions, including ones from an older generation: a slow controller's last
// failure stays visible. A route that opts into default Gateways also attaches
// to Gateways it does not name in spec, so an unmatched entry counts when it
// could be such a default attachment, i.e. it references a Gateway; an unmatched
// non-Gateway entry (a mesh Service the spec dropped) is a leftover.
//
// A listener-scoped entry for a Gateway that the spec names without a listener
// is how NGINX Gateway Fabric reports a single-listener Gateway, but it is also
// what a scoped parentRef widened to an unscoped one leaves behind. Only
// conditions written for the current generation tell the two apart, so only
// those count.
//
// The shared UI route status (resource-utils routeParentEvidence) uses the
// same membership and listener-scoped rules, but on an exact match it also
// drops conditions from an older generation.
func gatewayStatusParentMatch(ref map[string]any, specParents []any, routeNamespace string, attachedByDefault bool) gatewayParentMatch {
	if configrefs.GatewayParentRefInSpec(ref, specParents, routeNamespace) {
		return gatewayParentAllConditions
	}
	if attachedByDefault && len(ref) > 0 && configrefs.GatewayParentIsGateway(ref) {
		return gatewayParentAllConditions
	}
	if configrefs.GatewayParentRefExpandsSpec(ref, specParents, routeNamespace) {
		return gatewayParentCurrentConditions
	}
	return gatewayParentIgnored
}

// gatewayConditionObservedAt reports whether a condition records the given
// generation. A missing observedGeneration or generation proves nothing.
func gatewayConditionObservedAt(cond map[string]any, generation int64) bool {
	if generation <= 0 {
		return false
	}
	switch v := cond["observedGeneration"].(type) {
	case int64:
		return v == generation
	case float64:
		return int64(v) == generation
	default:
		return false
	}
}

// routeUsesDefaultGateways reports whether the route opts into attaching to
// default Gateways (Gateway API spec.useDefaultGateways). Such routes record
// Gateway parents in status that are not listed in spec.parentRefs.
func routeUsesDefaultGateways(u *unstructured.Unstructured) bool {
	v, found, _ := unstructured.NestedString(u.Object, "spec", "useDefaultGateways")
	return found && v != "" && v != "None"
}

// gatewayRouteMessage renders a collapsed gateway group's message. When every
// listener carries the same detail it names the affected listeners once; when
// they differ it lists each listener's detail so none is dropped.
func gatewayRouteMessage(gwLabel string, members []gwListenerCond) string {
	allSame := true
	for _, m := range members[1:] {
		if m.msg != members[0].msg {
			allSame = false
			break
		}
	}
	var sections []string
	for _, m := range members {
		if m.section != "" {
			sections = append(sections, m.section)
		}
	}
	if allSame {
		label := gwLabel
		switch len(sections) {
		case 0:
		case 1:
			label += " listener " + sections[0]
		default:
			label += " listeners " + strings.Join(sections, ", ")
		}
		return composeParentMessage(label, members[0].msg)
	}
	var parts []string
	for _, m := range members {
		switch {
		case m.section != "" && m.msg != "":
			parts = append(parts, m.section+" — "+m.msg)
		case m.section != "":
			parts = append(parts, m.section)
		case m.msg != "":
			parts = append(parts, m.msg)
		}
	}
	return composeParentMessage(gwLabel, strings.Join(parts, "; "))
}

// composeParentMessage prefixes the detector message with the parent (gateway or
// listener) context, tolerating either side being empty.
func composeParentMessage(label, msg string) string {
	switch {
	case label == "":
		return msg
	case msg == "":
		return label
	default:
		return label + ": " + msg
	}
}

func newConditionIssue(gvr schema.GroupVersionResource, kind, namespace, name string, severity Severity, reason, message string, transitionAt time.Time, transitionKnown bool, fingerprint string, createdAt time.Time) Issue {
	now := time.Now()
	firstSeen, lastSeen, onsetUnknown := conditionIssueTimes(now, transitionAt, transitionKnown)
	// Only compute issue_timing when we have a parsed condition timestamp.
	var timingR k8s.IssueTimingResult
	if !onsetUnknown {
		timingR = k8s.IssueTimingFromConditionLTT(transitionAt, createdAt, "condition")
	}
	iss := Issue{
		Severity:          severity,
		Source:            SourceCondition,
		Kind:              kind,
		Group:             gvr.Group,
		Namespace:         namespace,
		Name:              name,
		Reason:            reason,
		Message:           message,
		FirstSeen:         firstSeen,
		OnsetUnknown:      onsetUnknown,
		ResourceCreatedAt: createdAt,
		LastSeen:          lastSeen,
		Count:             1,
		Fingerprint:       fingerprint,
		IssueTiming:       timingR.IssueTiming,
		IssueTimingBasis:  timingR.Basis,
	}
	classifyIssue(&iss)
	enrichIdentity(&iss)
	return iss
}

func conditionIssueTimes(now, transitionAt time.Time, transitionKnown bool) (time.Time, time.Time, bool) {
	if !transitionKnown || transitionAt.IsZero() || transitionAt.After(now) {
		return time.Time{}, now, true
	}
	return transitionAt, transitionAt, false
}

func conditionTransitionTime(cond map[string]any) (time.Time, bool) {
	ts, _ := cond["lastTransitionTime"].(string)
	if ts == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// gatewayParentRef returns the gateway-level display label and identity key
// (without sectionName/port, so per-listener conditions collapse onto one gateway)
// plus the listener descriptor — sectionName, or a "port N" fallback — used to
// name the affected listeners in the collapsed message.
func gatewayParentRef(parent map[string]any) (gwLabel, gwKey, section string) {
	ref, _ := parent["parentRef"].(map[string]any)
	if len(ref) == 0 {
		return "", "unknown", ""
	}
	group, _ := ref["group"].(string)
	kind, _ := ref["kind"].(string)
	namespace, _ := ref["namespace"].(string)
	name, _ := ref["name"].(string)
	section, _ = ref["sectionName"].(string)
	if section == "" {
		if p, ok := ref["port"]; ok {
			section = "port " + toString(p)
		}
	}
	if group == "" {
		group = "gateway.networking.k8s.io"
	}
	if kind == "" {
		kind = "Gateway"
	}
	gwKey = strings.Join([]string{group, kind, namespace, name}, "/")
	displayName := name
	if namespace != "" {
		displayName = namespace + "/" + name
	}
	gwLabel = kind + " " + displayName
	return gwLabel, gwKey, section
}

func toString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

// isTransientCRDCondition reports whether a failing condition on a CRD object
// should be suppressed as in-flight rather than emitted as a
// failure. Three independent signals, any of which means "not a real problem":
//
//  1. The condition reason is in-progress per conditions.IsInProgressForIssues
//     — the shared transient set MINUS the genuine-failure reasons
//     (ArtifactFailed / ChartNotReady): the health badge may soften those to
//     "degraded" (still visible), but the Issues queue must surface them, not
//     drop them. This is the one place the Issues noise-floor deliberately
//     diverges from the health-display transient set.
//  2. spec.suspend == true — the object is intentionally paused (Flux
//     Kustomization/HelmRelease, Argo with suspend, suspended CronJob-style
//     CRDs), or a user paused its VM; a paused object reporting not-Ready is
//     expected.
//  3. status.observedGeneration < metadata.generation — the controller has not
//     yet reconciled the current spec, so the stale condition reflects the old
//     generation, not the live state.
func isTransientCRDCondition(u *unstructured.Unstructured, reason string) bool {
	if conditions.IsInProgressForIssues(reason) {
		return true
	}
	// Kargo writes these on Ready while a promotion, health check,
	// verification or discovery runs, and before a Stage has Freight.
	if resourceid.GroupFromAPIVersion(u.GetAPIVersion()) == kargo.Group && kargo.WaitingReason(reason) {
		return true
	}
	// Kargo couldn't judge the Stage's health, usually because Argo CD is
	// syncing the Application. It records no message here; the Stage's own
	// health issues say why.
	if kargo.Is(u, kargo.KindStage) && reason == "Unknown" {
		return true
	}
	if u.GetKind() == "Rollout" && strings.HasPrefix(strings.ToLower(u.GetAPIVersion()), "argoproj.io/") {
		phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
		pauseConditions, _, _ := unstructured.NestedSlice(u.Object, "status", "pauseConditions")
		if phase == "Paused" || len(pauseConditions) > 0 {
			if _, _, _, _, failed := argoRolloutFailure(u); !failed {
				return true
			}
		}
	}
	if conditions.IsSuspended(u) {
		return true
	}
	if gitops.ArtifactGeneratorPaused(u) {
		return true
	}
	// observedGeneration lags generation → controller hasn't caught up yet.
	// KServe InferenceService copies status.observedGeneration from whichever
	// child Deployment or Knative Service reconciled last rather than the
	// InferenceService's own metadata.generation, so never treat lag as transient.
	// Kargo moves a Stage's observedGeneration only once the Stage is ready, so
	// after an edit a lagging one says nothing about a failure being stale.
	isKargoStage := kargo.Is(u, kargo.KindStage)
	isKServeISVC := u.GetKind() == "InferenceService" && u.GetAPIVersion() == "serving.kserve.io/v1beta1"
	gen := u.GetGeneration()
	if gen > 0 && !isKServeISVC && !isKargoStage {
		if observed, ok, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration"); ok && observed > 0 && observed < gen {
			return true
		}
	}
	return false
}

// findLLMInferenceServiceCondition picks the most root-cause-specific failing
// condition on a KServe LLMInferenceService (v1alpha1/v1alpha2):
//  1. PresetsCombined (preset merge failure precedes downstream status)
//  2. Leaf workload, scaling, tokenizer, evictor, scheduler, and router conditions
//     (excluding WVAUnsupported on ScalingReady/PrefillScalingReady when WVA is absent)
//  3. Aggregate WorkloadsReady / RouterReady
//  4. Default readiness conditions (Ready, etc.)
//
// Informational conditions (PerModelPathsDropped, DisaggregatedSetUsed,
// ModelExpressReady) are deliberately excluded. Empty filtered tiers are skipped
// so findActionableCondition does not fall back to DefaultFalseConditionTypes.
func findLLMInferenceServiceCondition(u *unstructured.Unstructured, defaultTypes []string) (conditions.FalseCondition, bool) {
	stopIntent := strings.EqualFold(u.GetAnnotations()["serving.kserve.io/stop"], "true")
	filterTier := func(types []string) []string {
		return slices.DeleteFunc(slices.Clone(types), func(condType string) bool {
			c, _ := conditions.Find(u, condType)
			if stopIntent && c.Status == "False" && c.Reason == "Stopped" {
				return true
			}
			if (condType == "ScalingReady" || condType == "PrefillScalingReady") && c.Status == "False" && c.Reason == "WVAUnsupported" {
				return true
			}
			return false
		})
	}
	tiers := [][]string{
		{"PresetsCombined"},
		{
			"MainWorkloadReady",
			"WorkerWorkloadReady",
			"PrefillWorkloadReady",
			"PrefillWorkerWorkloadReady",
			"ScalingReady",
			"PrefillScalingReady",
			"TokenizerReady",
			"PVCEvictorReady",
			"SchedulerWorkloadReady",
			"HTTPRoutesReady",
			"GatewaysReady",
			"InferencePoolReady",
		},
		{"WorkloadsReady", "RouterReady"},
		defaultTypes,
	}
	for _, tier := range tiers {
		filtered := filterTier(tier)
		if len(filtered) == 0 {
			continue
		}
		if c, found := findActionableCondition(u, filtered...); found {
			return c, true
		}
	}
	return conditions.FalseCondition{}, false
}

func classifyDynamicScope(p Provider, gvr schema.GroupVersionResource, kind string) (bool, string, string) {
	if sp, ok := p.(dynamicScopeProvider); ok {
		if namespaced, known := sp.NamespacedForGVR(gvr); known {
			return !namespaced, gvr.Group, gvr.Resource
		}
	}
	var disc *k8s.ResourceDiscovery
	if cp, ok := p.(*CacheProvider); ok {
		disc = cp.discovery
	}
	return disc.ClassifyKindScope(kind, gvr.Group)
}

// isCuratedCRDKind reports whether a curated detector already owns this
// (group, kind), so the generic CRD fallback must skip it to avoid a
// double-report. CAPI is deliberately kind-specific: the curated detector owns
// core Cluster/Machine/KCP/MHC shapes, while provider CRDs such as AWSMachine
// and bootstrap configs still need the generic condition fallback.
func isCuratedCRDKind(group, kind string) bool {
	switch group {
	case "cluster.x-k8s.io":
		switch kind {
		case "Cluster", "Machine", "MachineDeployment", "MachineHealthCheck":
			return true
		}
	case "controlplane.cluster.x-k8s.io":
		return kind == "KubeadmControlPlane"
	case "argoproj.io":
		return kind == "Application"
	case "kustomize.toolkit.fluxcd.io":
		return kind == "Kustomization"
	case "helm.toolkit.fluxcd.io":
		return kind == "HelmRelease"
	}
	return false
}

// condTypeReason combines the condition type (e.g. "Ready") and the
// optional reason ("CrashLoopBackOff") into one display string. When
// reason is empty, falls back to "<Type>=False".
func condTypeReason(condType, reason string) string {
	if reason != "" {
		return condType + ": " + reason
	}
	return condType + "=False"
}

// argoRolloutFailure returns the definitive failing condition of an Argo
// Rollout, in root-cause-first order: an invalid spec, then a progress-deadline
// stall. Both are unambiguous failures (no in-progress ambiguity), so the
// caller promotes them to critical and uses their reason instead of the generic
// Healthy=False/RolloutHealthy the condition reader would otherwise surface.
// ok=false leaves the generic reason untouched.
func argoRolloutFailure(u *unstructured.Unstructured) (reason, message string, transitionAt time.Time, transitionKnown, ok bool) {
	conds, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	if !found {
		return "", "", time.Time{}, false, false
	}
	type condResult struct {
		status, reason, message, ltt string
	}
	lookup := func(condType string) (res condResult) {
		for _, c := range conds {
			cm, isMap := c.(map[string]any)
			if !isMap {
				continue
			}
			if ct, _ := cm["type"].(string); ct == condType {
				res.status, _ = cm["status"].(string)
				res.reason, _ = cm["reason"].(string)
				res.message, _ = cm["message"].(string)
				res.ltt, _ = cm["lastTransitionTime"].(string)
				return
			}
		}
		return
	}
	parseTransition := func(ltt string) (time.Time, bool) {
		if ltt == "" {
			return time.Time{}, false
		}
		t, err := time.Parse(time.RFC3339, ltt)
		if err != nil {
			log.Printf("[issues] Failed to parse Rollout condition lastTransitionTime %q: %v", ltt, err)
			return time.Time{}, false
		}
		return t, true
	}
	if c := lookup("InvalidSpec"); c.status == "True" {
		rolloutReason := "InvalidSpec"
		if c.reason != "" && c.reason != "InvalidSpec" {
			rolloutReason = condTypeReason("InvalidSpec", c.reason)
		}
		transitionAt, known := parseTransition(c.ltt)
		return rolloutReason, c.message, transitionAt, known, true
	}
	if c := lookup("Progressing"); c.status == "False" && c.reason == "ProgressDeadlineExceeded" {
		transitionAt, known := parseTransition(c.ltt)
		return condTypeReason("Progressing", c.reason), c.message, transitionAt, known, true
	}
	return "", "", time.Time{}, false, false
}

// ---------------------------------------------------------------------------
// Source-specific normalization
// ---------------------------------------------------------------------------
