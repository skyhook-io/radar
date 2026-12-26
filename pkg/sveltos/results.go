package sveltos

import (
	"cmp"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
)

type Results struct {
	Rows        []Result `json:"rows"`
	Unavailable bool     `json:"unavailable,omitempty"`
}

type Result struct {
	Target         resourceid.Ref  `json:"target"`
	ClusterSummary *resourceid.Ref `json:"clusterSummary,omitempty"`
	State          string          `json:"state"`
	Reason         string          `json:"reason,omitempty"`
	OutsideMatch   bool            `json:"outsideMatch,omitempty"`
}

var clusterGroups = map[string]string{"SveltosCluster": ClusterGroup, "Cluster": "cluster.x-k8s.io"}

func clusterSet(profile *unstructured.Unstructured, path ...string) sets.Set[resourceid.Ref] {
	raw, _, _ := unstructured.NestedFieldNoCopy(profile.Object, path...)
	refs, _ := raw.([]any)
	out := sets.New[resourceid.Ref]()
	for _, raw := range refs {
		ref, _ := raw.(map[string]any)
		kind := cmp.Or(stringField(ref, "kind"), "SveltosCluster")
		out.Insert(resourceid.NewRef(clusterGroups[kind], kind, cmp.Or(stringField(ref, "namespace"), profile.GetNamespace()), stringField(ref, "name")))
	}
	return out
}

// confirmedClusters is nil outside a rollout. Sveltos restarts the list on a later pass, so a cluster missing from it may still be up to date.
func confirmedClusters(profile *unstructured.Unstructured) sets.Set[resourceid.Ref] {
	for _, list := range []string{"updatedClusters", "updatingClusters"} {
		if hash, _, _ := unstructured.NestedString(profile.Object, "status", list, "hash"); hash != "" {
			return clusterSet(profile, "status", "updatedClusters", "clusters")
		}
	}
	return nil
}

func profileHold(profile *unstructured.Unstructured) string {
	facts := DescribeObject(profile)
	if facts == nil {
		return "Radar couldn’t check the current profile."
	}
	switch facts.State {
	case "Paused", "Pause requested":
		return "The profile is paused."
	case "Suspended", "Resume requested":
		return "Profile reconciliation is suspended."
	}
	return ""
}

func clusterHold(kind string, cluster *unstructured.Unstructured) string {
	if kind != "SveltosCluster" {
		return ""
	}
	if cluster != nil {
		if paused, _, _ := unstructured.NestedBool(cluster.Object, "spec", "paused"); paused {
			return "The cluster is paused."
		}
		switch state := DescribeObject(cluster).State; state {
		case "Connected":
			return ""
		case "Down", "Not ready":
			return "The cluster is " + strings.ToLower(state) + "."
		}
	}
	return "Radar couldn’t confirm cluster readiness."
}

// ResultsFor joins reads authorized by the caller. A missing key denies access, false means unsynced, and "" covers all namespaces.
func ResultsFor(page *unstructured.Unstructured, summaries []*unstructured.Unstructured, loaded map[string]bool, profiles map[types.UID]*unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured) *Results {
	out := &Results{Rows: []Result{}}
	reverse := page.GetKind() == "SveltosCluster"
	pending := map[resourceid.Ref]Result{}

	available := func(ns string) bool { return loaded[""] || loaded[ns] }
	out.Unavailable = reverse && !available(page.GetNamespace())
	for target := range clusterSet(page, "status", "matchingClusters") {
		row := Result{Target: target, State: "Pending", Reason: "Sveltos hasn’t recorded a result yet."}
		_, all := loaded[""]
		if _, allowed := loaded[target.Namespace]; !allowed && !all {
			row.State, row.Reason = "No access", "You don’t have access to results in this namespace."
		} else if !available(target.Namespace) {
			row.State, row.Reason = "Unavailable", "Radar hasn’t loaded results for this namespace."
		} else if hold := clusterHold(target.Kind, clusters[target]); hold != "" {
			row.Reason = hold + " " + row.Reason
		}
		pending[target] = row
	}
	confirmed := confirmedClusters(page)
	kinds := map[string]string{"Sveltos": "SveltosCluster", "Capi": "Cluster"}
	for _, u := range summaries {
		spec, _ := u.Object["spec"].(map[string]any)
		ns, name := u.GetNamespace(), stringField(spec, "clusterName")
		kind := kinds[stringField(spec, "clusterType")]
		if ns != stringField(spec, "clusterNamespace") || !available(ns) || name == "" || kind == "" ||
			reverse && (kind != page.GetKind() || ns != page.GetNamespace() || name != page.GetName()) {
			continue
		}
		target := resourceid.NewRef(clusterGroups[kind], kind, ns, name)
		summary := resourceid.NewRef(ConfigGroup, "ClusterSummary", ns, u.GetName())
		row := Result{ClusterSummary: &summary}
		profile, cluster := page, clusters[target]
		if owner := profileOwner(u); owner.UID != "" {
			ownerNS := ns
			if owner.Kind == "ClusterProfile" {
				ownerNS = ""
			}
			if reverse {
				profile, cluster = profiles[owner.UID], page
				row.Target = resourceid.NewRef(ConfigGroup, owner.Kind, ownerNS, owner.Name)
			} else if page.GetUID() == owner.UID && page.GetKind() == owner.Kind && page.GetName() == owner.Name && ownerNS == page.GetNamespace() {
				row.Target = target
			}
		}
		if row.Target.Name == "" {
			continue
		}
		_, matched := pending[target]
		delete(pending, target)
		if reverse {
			matched, confirmed = true, nil
			if profile != nil {
				matched, confirmed = clusterSet(profile, "status", "matchingClusters").Has(target), confirmedClusters(profile)
			}
		}
		row.OutsideMatch = !matched
		status, _ := u.Object["status"].(map[string]any)
		facts := DescribeObject(u)
		row.State = facts.State
		reason := facts.problem.message
		switch row.State {
		case "Failed":
			if mode, _, _ := unstructured.NestedString(spec, "clusterProfileSpec", "syncMode"); mode == "DryRun" {
				row.State = "Dry run failed"
			}
		case "Not reported":
			reason = "Sveltos hasn’t reported a result for every feature yet."
		case "Blocked":
			reason = cmp.Or(facts.Dependencies, "Sveltos hasn’t reported what is blocking delivery.")
		case "Paused":
			reason = stringField(status, "suspensionReason")
		case "Delivered", "Dry run":
			// The page header already shows what holds the page's own object.
			var shown string
			if shown, reason = profileHold(profile), clusterHold(kind, cluster); reverse {
				shown, reason = reason, shown
			}
			if row.State == "Dry run" {
				break
			}
			if matched && shown == "" && reason == "" && confirmed != nil && !confirmed.Has(target) {
				reason = "Sveltos is rolling out this profile and hasn’t confirmed this cluster yet."
			}
			if !matched || shown != "" || reason != "" {
				row.State = "Delivered earlier"
			} else if mode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode"); reverse && mode == "OneTime" {
				reason = "Later profile edits don’t reach this cluster."
			}
		}
		row.Reason = strings.TrimSpace(SafeControllerMessage(reason))
		if message := []rune(row.Reason); len(message) > 360 {
			row.Reason = string(message[:360]) + "…"
		}
		out.Rows = append(out.Rows, row)
	}
	for _, row := range pending {
		out.Rows = append(out.Rows, row)
	}
	summaryName := func(row Result) string {
		if row.ClusterSummary == nil {
			return ""
		}
		return row.ClusterSummary.Name
	}
	slices.SortFunc(out.Rows, func(a, b Result) int {
		return cmp.Or(cmp.Compare(deliveryOrder[a.State], deliveryOrder[b.State]), cmp.Compare(a.Target.Namespace, b.Target.Namespace),
			cmp.Compare(a.Target.Name, b.Target.Name), cmp.Compare(a.Target.Kind, b.Target.Kind), cmp.Compare(summaryName(a), summaryName(b)))
	})
	return out
}

var deliveryOrder = map[string]int{
	"Failed": 1, "In conflict": 2, "Would conflict": 3, "Dry run failed": 4, "Blocked": 5,
	"In progress": 6, "Pending": 7, "Paused": 8, "Cleaning up": 9, "Not reported": 10,
	"Unavailable": 11, "No access": 12, "Delivered earlier": 13, "Dry run": 14, "Delivered": 15,
}

func profileOwner(summary *unstructured.Unstructured) metav1.OwnerReference {
	for _, owner := range summary.GetOwnerReferences() {
		if resourceid.GroupFromAPIVersion(owner.APIVersion) == ConfigGroup && (owner.Kind == "Profile" || owner.Kind == "ClusterProfile") {
			return owner
		}
	}
	return metav1.OwnerReference{}
}

// ProfileRollup is what a list row shows of a profile's results. Counts covers the clusters the profile matches now.
type ProfileRollup struct {
	State  string         `json:"state"`
	Worst  string         `json:"worst"`
	Counts map[string]int `json:"counts"`
}

// ProfileRollups takes the same authorized reads as ResultsFor.
func ProfileRollups(pages, summaries []*unstructured.Unstructured, loaded map[string]bool, clusters map[resourceid.Ref]*unstructured.Unstructured) map[types.UID]ProfileRollup {
	byOwner := map[types.UID][]*unstructured.Unstructured{}
	for _, summary := range summaries {
		uid := profileOwner(summary).UID
		byOwner[uid] = append(byOwner[uid], summary)
	}
	out := make(map[types.UID]ProfileRollup, len(pages))
	for _, page := range pages {
		entry := ProfileRollup{State: DescribeObject(page).State}
		entry.Counts, entry.Worst = ResultsFor(page, byOwner[page.GetUID()], loaded, nil, clusters).Rollup()
		out[page.GetUID()] = entry
	}
	return out
}

func (r *Results) Rollup() (map[string]int, string) {
	counts := map[string]int{}
	var worst string
	for _, row := range r.Rows {
		if !row.OutsideMatch {
			worst = cmp.Or(worst, row.State)
			counts[row.State]++
		}
	}
	return counts, worst
}
