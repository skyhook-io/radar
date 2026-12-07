package issues

import (
	"fmt"
	"slices"
	"strings"
	"time"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

func isSveltosIssueKind(group, kind string) bool {
	return sveltos.IsIssueKind(group, kind)
}

func sveltosSuppressesGenericConditions(group, kind string) bool {
	return (group == sveltos.ConfigGroup && kind == "ClusterSummary") ||
		(group == sveltos.ClusterGroup && kind == "SveltosCluster")
}

func detectSveltosIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	return detectSveltosIssuesAt(gvr, kind, u, time.Now())
}

func detectSveltosIssuesAt(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) []Issue {
	if u == nil || !sveltos.IsIssueKind(gvr.Group, kind) {
		return nil
	}
	findings := sveltos.EvaluateObjectIssuesRedacted(u, now, aicontext.RedactSecrets)
	if len(findings) == 0 {
		return nil
	}
	out := make([]Issue, 0, len(findings))
	created := u.GetCreationTimestamp().Time
	for _, f := range findings {
		out = append(out, newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), SeverityWarning,
			f.Reason, f.Message, time.Time{}, false, f.Fingerprint, created))
	}
	return out
}

func findWatchedGVR(p Provider, group, kind string) (schema.GroupVersionResource, bool) {
	for _, g := range p.WatchedDynamic() {
		if g.Group == group && p.KindForGVR(g) == kind {
			return g, true
		}
	}
	return schema.GroupVersionResource{}, false
}

func findWatchedSveltosGVR(p Provider, kind string) (schema.GroupVersionResource, bool) {
	return findWatchedGVR(p, sveltos.ConfigGroup, kind)
}

func listSyncedDynamicNS(p Provider, gvr schema.GroupVersionResource, ns string) ([]*unstructured.Unstructured, bool) {
	synced := true
	if sp, ok := p.(dynamicSyncProvider); ok {
		synced = sp.DynamicNamespaceSynced(gvr, ns)
	}
	items, err := p.ListDynamic(gvr, ns)
	return items, err == nil && synced
}

// detectSveltosRolloutHaltedIssues raises SveltosRolloutHalted on a
// ClusterProfile or Profile when at least one matched target is waiting for a
// rollout slot and every cluster in the active updatingClusters wave is failing.
// RequiredReads names ClusterSummaries in every updatingClusters namespace and
// every waiting target namespace consulted to establish waiting > 0.
func detectSveltosRolloutHaltedIssues(p Provider, profileGVR schema.GroupVersionResource, kind string, profiles []*unstructured.Unstructured) []Issue {
	if len(profiles) == 0 || (kind != "ClusterProfile" && kind != "Profile") {
		return nil
	}
	sumGVR, hasSum := findWatchedSveltosGVR(p, "ClusterSummary")
	if !hasSum {
		return nil
	}
	scGVR, hasSC := findWatchedGVR(p, sveltos.ClusterGroup, "SveltosCluster")
	capiGVR, hasCAPI := findWatchedGVR(p, sveltos.CAPIGroup, "Cluster")

	type nsRead struct {
		items []*unstructured.Unstructured
		ok    bool
	}
	sumCache := make(map[string]nsRead)
	summariesIn := func(ns string) nsRead {
		if r, ok := sumCache[ns]; ok {
			return r
		}
		items, ok := listSyncedDynamicNS(p, sumGVR, ns)
		r := nsRead{items: items, ok: ok}
		sumCache[ns] = r
		return r
	}
	regCache := make(map[string]nsRead)
	regsIn := func(gvr schema.GroupVersionResource, has bool, ns string) nsRead {
		if !has {
			return nsRead{}
		}
		k := gvr.Group + "/" + gvr.Resource + "/" + ns
		if r, ok := regCache[k]; ok {
			return r
		}
		items, ok := listSyncedDynamicNS(p, gvr, ns)
		r := nsRead{items: items, ok: ok}
		regCache[k] = r
		return r
	}

	var out []Issue
	for _, prof := range profiles {
		if prof == nil || prof.GetDeletionTimestamp() != nil || !sveltos.HasActiveRolloutWave(prof) {
			continue
		}
		updating, _, _ := unstructured.NestedSlice(prof.Object, "status", "updatingClusters", "clusters")
		matching, _, _ := unstructured.NestedSlice(prof.Object, "status", "matchingClusters")
		if len(matching) == 0 {
			continue
		}

		sumNS := make(map[string]bool)
		scNS := make(map[string]bool)
		capiNS := make(map[string]bool)
		addClusterNS := func(raw []any, collectRegs bool) {
			for _, item := range raw {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				ns, _ := m["namespace"].(string)
				if ns == "" {
					continue
				}
				if kind == "Profile" && ns != prof.GetNamespace() {
					continue
				}
				sumNS[ns] = true
				if collectRegs {
					if cKind, _ := m["kind"].(string); cKind == "Cluster" {
						capiNS[ns] = true
					} else {
						scNS[ns] = true
					}
				}
			}
		}
		addClusterNS(updating, false)
		addClusterNS(matching, true)

		var summaries []*unstructured.Unstructured
		var regs []*unstructured.Unstructured
		coveredNS := make(map[string]bool, len(sumNS))
		for ns := range sumNS {
			r := summariesIn(ns)
			if r.ok {
				coveredNS[ns] = true
				summaries = append(summaries, r.items...)
			}
		}
		for ns := range scNS {
			if scR := regsIn(scGVR, hasSC, ns); scR.ok {
				regs = append(regs, scR.items...)
			}
		}
		for ns := range capiNS {
			if capiR := regsIn(capiGVR, hasCAPI, ns); capiR.ok {
				regs = append(regs, capiR.items...)
			}
		}
		scopeRead := sveltos.ScopeRead{
			Covers: func(ns string) bool { return coveredNS[ns] },
		}

		d := sveltos.ReadDeliveryWithOptions(prof, summaries, scopeRead, sveltos.DeliveryOptions{
			Registrations: regs,
		})
		if len(d.RolloutHaltedBy) == 0 || d.Counts.Waiting == 0 {
			continue
		}

		reqNS := make(map[string]bool)
		reqSCNS := make(map[string]bool)
		reqCAPINS := make(map[string]bool)
		haltedNames := make([]string, 0, len(d.RolloutHaltedBy))
		for _, ref := range d.RolloutHaltedBy {
			if ref.Namespace != "" {
				reqNS[ref.Namespace] = true
			}
			haltedNames = append(haltedNames, ref.Name)
		}
		for _, td := range d.Targets {
			if td.Detail.State == sveltos.StateWaiting && td.Detail.Ref.Namespace != "" {
				reqNS[td.Detail.Ref.Namespace] = true
				if td.Detail.Ref.Group == sveltos.CAPIGroup && td.Detail.Ref.Kind == "Cluster" {
					reqCAPINS[td.Detail.Ref.Namespace] = true
				} else {
					reqSCNS[td.Detail.Ref.Namespace] = true
				}
			}
		}
		sortedReqNS := make([]string, 0, len(reqNS))
		for ns := range reqNS {
			sortedReqNS = append(sortedReqNS, ns)
		}
		slices.Sort(sortedReqNS)

		requiredReads := make([]EvidenceRead, 0, len(sortedReqNS)+len(reqSCNS)+len(reqCAPINS))
		for _, ns := range sortedReqNS {
			requiredReads = append(requiredReads, EvidenceRead{
				Group:     sveltos.ConfigGroup,
				Resource:  sumGVR.Resource,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			})
		}
		if len(reqSCNS) > 0 {
			sortedSC := make([]string, 0, len(reqSCNS))
			for ns := range reqSCNS {
				sortedSC = append(sortedSC, ns)
			}
			slices.Sort(sortedSC)
			scRes := scGVR.Resource
			if scRes == "" {
				scRes = "sveltosclusters"
			}
			for _, ns := range sortedSC {
				requiredReads = append(requiredReads, EvidenceRead{
					Group:     sveltos.ClusterGroup,
					Resource:  scRes,
					Namespace: ns,
					Verb:      "list",
					Exact:     true,
				})
			}
		}
		if len(reqCAPINS) > 0 {
			sortedCAPI := make([]string, 0, len(reqCAPINS))
			for ns := range reqCAPINS {
				sortedCAPI = append(sortedCAPI, ns)
			}
			slices.Sort(sortedCAPI)
			capiRes := capiGVR.Resource
			if capiRes == "" {
				capiRes = "clusters"
			}
			for _, ns := range sortedCAPI {
				requiredReads = append(requiredReads, EvidenceRead{
					Group:     sveltos.CAPIGroup,
					Resource:  capiRes,
					Namespace: ns,
					Verb:      "list",
					Exact:     true,
				})
			}
		}

		profileLabel := "ClusterProfile " + prof.GetName()
		if kind == "Profile" {
			profileLabel = "Profile " + prof.GetNamespace() + "/" + prof.GetName()
		}
		waitingWord := "clusters are"
		if d.Counts.Waiting == 1 {
			waitingWord = "cluster is"
		}
		msg := fmt.Sprintf("%s rollout is halted: updates are failing on %s and %d %s waiting for a rollout slot.",
			profileLabel, strings.Join(haltedNames, ", "), d.Counts.Waiting, waitingWord)

		iss := newConditionIssue(profileGVR, kind, prof.GetNamespace(), prof.GetName(), SeverityWarning,
			"SveltosRolloutHalted", aicontext.RedactSecrets(msg), time.Time{}, false, "", prof.GetCreationTimestamp().Time)
		iss.RequiredReads = requiredReads
		out = append(out, iss)
	}
	return out
}

type sveltosBlockedObserver interface {
	ObserveSveltosBlocked(uid types.UID, blocked bool, now time.Time) time.Time
}

// detectSveltosTargetBlockedIssues raises SveltosTargetBlocked on a
// ClusterSummary with a Blocked feature using pkg/sveltos.EvaluateTargetBlocked:
// immediately (0s) when a dependency from the summary's embedded dependsOn is
// failed or in conflict on that cluster (gated via RequiredReads with a
// degraded subject-only fallback after TargetBlockedGrace), or after
// TargetBlockedGrace measured from the blocked transition time (or Radar's
// first observation when Sveltos records none).
func detectSveltosTargetBlockedIssues(p Provider, sumGVR schema.GroupVersionResource, summaries []*unstructured.Unstructured, now time.Time) []Issue {
	if len(summaries) == 0 {
		return nil
	}

	observer, _ := p.(sveltosBlockedObserver)
	cpGVR, hasCP := findWatchedSveltosGVR(p, "ClusterProfile")
	profGVR, hasProf := findWatchedSveltosGVR(p, "Profile")

	var cpList []*unstructured.Unstructured
	cpLoaded := false
	loadClusterProfiles := func() []*unstructured.Unstructured {
		if !cpLoaded {
			cpLoaded = true
			if hasCP {
				cpList, _ = listSyncedDynamicNS(p, cpGVR, "")
			}
		}
		return cpList
	}

	profByNS := make(map[string][]*unstructured.Unstructured)
	loadProfiles := func(ns string) []*unstructured.Unstructured {
		if items, ok := profByNS[ns]; ok {
			return items
		}
		var items []*unstructured.Unstructured
		if hasProf {
			items, _ = listSyncedDynamicNS(p, profGVR, ns)
		}
		profByNS[ns] = items
		return items
	}

	sumByNS := make(map[string][]*unstructured.Unstructured)
	sumOKByNS := make(map[string]bool)
	loadSummariesNS := func(ns string) ([]*unstructured.Unstructured, bool) {
		if items, ok := sumByNS[ns]; ok {
			return items, sumOKByNS[ns]
		}
		items, ok := listSyncedDynamicNS(p, sumGVR, ns)
		sumByNS[ns] = items
		sumOKByNS[ns] = ok
		return items, ok
	}

	var out []Issue
	for _, sum := range summaries {
		if sum == nil {
			continue
		}
		blocked := sveltos.SummaryHasBlockedFeature(sum)
		var observedSince time.Time
		if observer != nil {
			observedSince = observer.ObserveSveltosBlocked(sum.GetUID(), blocked, now)
		}
		if !blocked {
			continue
		}

		var depProfiles []*unstructured.Unstructured
		var depResource string
		if ownerKind, ownerNS, _, _, hasOwner := sveltos.SummaryOwner(sum); hasOwner {
			if ownerKind == "ClusterProfile" && hasCP {
				depProfiles = loadClusterProfiles()
				depResource = cpGVR.Resource
			} else if ownerKind == "Profile" && hasProf {
				depProfiles = loadProfiles(ownerNS)
				depResource = profGVR.Resource
			}
		}
		nsSums, nsOK := loadSummariesNS(sum.GetNamespace())
		ev := sveltos.EvaluateTargetBlocked(sveltos.TargetBlockedInput{
			Summary:            sum,
			DependencyProfiles: depProfiles,
			TargetSummaries:    nsSums,
			TargetSummariesOK:  nsOK,
			ObservedSince:      observedSince,
			Now:                now,
			Redact:             aicontext.RedactSecrets,
		})
		if !ev.Blocked {
			continue
		}

		created := sum.GetCreationTimestamp().Time
		onsetKnown := !ev.Onset.IsZero()
		if ev.FailingDepName != "" {
			iss := newConditionIssue(sumGVR, "ClusterSummary", sum.GetNamespace(), sum.GetName(), SeverityWarning,
				"SveltosTargetBlocked", ev.FullMessage, ev.Onset, onsetKnown, "", created)
			iss.RequiredReads = []EvidenceRead{
				{Group: sveltos.ConfigGroup, Resource: depResource, Namespace: ev.FailingDepNS, Verb: "list", Exact: true},
				{Group: sveltos.ConfigGroup, Resource: sumGVR.Resource, Namespace: sum.GetNamespace(), Verb: "list", Exact: true},
			}
			if ev.PastGrace {
				iss.Degraded = &DegradedFinding{
					Message:          ev.SubjectMessage,
					KeepSubjectOnset: true,
				}
			}
			out = append(out, iss)
			continue
		}

		if ev.PastGrace {
			out = append(out, newConditionIssue(sumGVR, "ClusterSummary", sum.GetNamespace(), sum.GetName(), SeverityWarning,
				"SveltosTargetBlocked", ev.SubjectMessage, ev.Onset, onsetKnown, "", created))
		}
	}
	return out
}

// detectSveltosPlanConflictIssues raises SveltosWouldConflict on a dry-run
// ClusterSummary when its matching ClusterReport is already watched/cached and
// reports any Conflict action. It never starts a new watch when ClusterReports
// are not watched.
func detectSveltosPlanConflictIssues(p Provider, sumGVR schema.GroupVersionResource, summaries []*unstructured.Unstructured) []Issue {
	if len(summaries) == 0 {
		return nil
	}
	repGVR, hasRep := findWatchedSveltosGVR(p, "ClusterReport")
	if !hasRep {
		return nil
	}

	type nsRead struct {
		items []*unstructured.Unstructured
		ok    bool
	}
	repByNS := make(map[string]nsRead)
	reportsIn := func(ns string) nsRead {
		if r, ok := repByNS[ns]; ok {
			return r
		}
		items, ok := listSyncedDynamicNS(p, repGVR, ns)
		r := nsRead{items: items, ok: ok}
		repByNS[ns] = r
		return r
	}

	var out []Issue
	for _, sum := range summaries {
		if sum == nil || sveltos.SummarySyncMode(sum) != "DryRun" {
			continue
		}
		ns := sum.GetNamespace()
		if ns == "" {
			continue
		}
		r := reportsIn(ns)
		if !r.ok || len(r.items) == 0 {
			continue
		}
		findings := sveltos.EvaluateSummaryPlanIssues(sum, r.items)
		if len(findings) == 0 {
			continue
		}
		created := sum.GetCreationTimestamp().Time
		for _, f := range findings {
			iss := newConditionIssue(sumGVR, "ClusterSummary", ns, sum.GetName(), SeverityWarning,
				f.Reason, aicontext.RedactSecrets(f.Message), time.Time{}, false, f.Fingerprint, created)
			iss.RequiredReads = []EvidenceRead{{
				Group:     sveltos.ConfigGroup,
				Resource:  repGVR.Resource,
				Namespace: ns,
				Verb:      "list",
				Exact:     true,
			}}
			out = append(out, iss)
		}
	}
	return out
}
