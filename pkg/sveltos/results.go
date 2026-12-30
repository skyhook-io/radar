package sveltos

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
)

type Rollout struct {
	Limit      int    `json:"limit"`
	Updated    int    `json:"updated"`
	Updating   int    `json:"updating"`
	Waiting    int    `json:"waiting"`
	Unreadable int    `json:"unreadable,omitempty"`
	Message    string `json:"message,omitempty"`
	stalled    sets.Set[resourceid.Ref]
}

type NonMatch struct {
	Target   resourceid.Ref `json:"target"`
	Reason   string         `json:"reason"`
	distance int
}

type Results struct {
	lastApplied      time.Time
	PartialSummaries bool            `json:"partialSummaries,omitempty"`
	Plans            map[string]Plan `json:"plans,omitempty"`
	Resume           *ResumePreview  `json:"resume,omitempty"`
	NotMatching      []NonMatch      `json:"notMatching,omitempty"`
	MatchNotes       []string        `json:"matchNotes,omitempty"`
	Rollout          *Rollout        `json:"rollout,omitempty"`
	Rows             []Result        `json:"rows"`
	Unavailable      bool            `json:"unavailable,omitempty"`
}

type ManagedRelease struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func managedReleases(status map[string]any) []ManagedRelease {
	managing := sets.New[ManagedRelease]()
	conflicts := sets.New[ManagedRelease]()
	items, _ := status["helmReleaseSummaries"].([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		ns, name := stringField(entry, "releaseNamespace"), stringField(entry, "releaseName")
		if ns == "" || name == "" {
			continue
		}
		release := ManagedRelease{Namespace: ns, Name: name}
		switch entry["status"] {
		case "Managing":
			managing.Insert(release)
		case "Conflict":
			// Sveltos can retain the previous Managing entry after losing a release.
			conflicts.Insert(release)
		}
	}
	return slices.SortedFunc(maps.Keys(managing.Difference(conflicts)), func(a, b ManagedRelease) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
}

type Blocker struct {
	// Object is the contested Helm release or resource, empty for a dependency.
	Object         string          `json:"object,omitempty"`
	Profile        resourceid.Ref  `json:"profile"`
	ClusterSummary *resourceid.Ref `json:"clusterSummary,omitempty"`
}

type Result struct {
	Preview          *Preview          `json:"preview,omitempty"`
	Failures         []Failure         `json:"failures,omitempty"`
	ConflictsOmitted int               `json:"conflictsOmitted,omitempty"`
	Conflicts        []ReleaseConflict `json:"conflicts,omitempty"`
	Blockers         []Blocker         `json:"blockers,omitempty"`
	MatchReason      string            `json:"matchReason,omitempty"`
	RolloutNote      string            `json:"rolloutNote,omitempty"`
	Target           resourceid.Ref    `json:"target"`
	ClusterSummary   *resourceid.Ref   `json:"clusterSummary,omitempty"`
	SyncMode         string            `json:"syncMode,omitempty"`
	Releases         []ManagedRelease  `json:"releases,omitempty"`
	State            string            `json:"state"`
	Reason           string            `json:"reason,omitempty"`
	OutsideMatch     bool              `json:"outsideMatch,omitempty"`
	liveSummary      bool
	earlier          bool
	waitingForSlot   bool
}

var clusterGroups = map[string]string{"SveltosCluster": ClusterGroup, "Cluster": "cluster.x-k8s.io"}

type TargetFailure struct {
	Target  resourceid.Ref
	Message string
	// Another write won the race. Sveltos tries again within seconds.
	retrying bool
}

var deletingSummary = regexp.MustCompile(`^ClusterSummary \S+ being deleted$`)

func (f TargetFailure) Name() string {
	return f.Target.Kind + " " + f.Target.Namespace + "/" + f.Target.Name
}

// FailedTargets lists the matching clusters whose ClusterSummary Sveltos couldn't create or update.
// It leaves out writes that lost a race, which Sveltos repeats within seconds.
func FailedTargets(profile *unstructured.Unstructured) []TargetFailure {
	return slices.DeleteFunc(targetFailures(profile), func(f TargetFailure) bool { return f.retrying })
}

// Sveltos clears an entry by its full reference, so one with an outdated API version stays forever.
func targetFailures(profile *unstructured.Unstructured) []TargetFailure {
	status, _ := profile.Object["status"].(map[string]any)
	failures, _ := status["failedClusters"].([]any)
	if len(failures) == 0 {
		return nil
	}
	versions := map[resourceid.Ref]string{}
	matching, _ := status["matchingClusters"].([]any)
	for _, item := range matching {
		ref, _ := item.(map[string]any)
		versions[clusterRef(ref)] = stringField(ref, "apiVersion")
	}
	var out []TargetFailure
	for _, item := range failures {
		failure, _ := item.(map[string]any)
		ref, _ := failure["clusterRef"].(map[string]any)
		target, message := clusterRef(ref), strings.TrimSpace(stringField(failure, "failureMessage"))
		version, matched := versions[target]
		if !matched || target.Group == "" || version != stringField(ref, "apiVersion") || deletingSummary.MatchString(message) {
			continue
		}
		out = append(out, TargetFailure{Target: target, Message: SafeControllerMessage(message), retrying: strings.Contains(message, "the object has been modified")})
	}
	return out
}

func failedClusters(profile *unstructured.Unstructured) map[resourceid.Ref]TargetFailure {
	out := map[resourceid.Ref]TargetFailure{}
	for _, f := range targetFailures(profile) {
		out[f.Target] = f
	}
	return out
}

// describe explains a failed write on row. oldMode is what the cluster still runs with, or empty when Radar can't tell.
func (f TargetFailure) describe(row *Result, profile *unstructured.Unstructured, oldMode string) {
	if f.retrying {
		if row.State == "Delivered" || row.State == "Dry run" {
			row.State, row.Reason = "Pending", "Sveltos is retrying the latest profile changes."
		}
		return
	}
	mode, _, _ := unstructured.NestedString(profile.Object, "spec", "syncMode")
	what := "This profile’s latest version didn’t reach the cluster. "
	row.State = "Failed"
	if mode == "DryRun" && oldMode == "DryRun" {
		row.State = "Dry run failed"
	} else if mode == "DryRun" && oldMode != "" {
		what = "The switch to dry run didn’t reach the cluster, so changes can still go live. "
	}
	row.Reason = resultReason(what + f.Message)
}

func clusterRef(ref map[string]any) resourceid.Ref {
	kind := stringField(ref, "kind")
	return resourceid.NewRef(clusterGroups[kind], kind, stringField(ref, "namespace"), stringField(ref, "name"))
}

func resultReason(reason string) string {
	reason = strings.TrimSpace(SafeControllerMessage(reason))
	if message := []rune(reason); len(message) > 360 {
		return string(message[:360]) + "…"
	}
	return reason
}

func appliedBeforeRegistration(cluster *unstructured.Unstructured, status map[string]any) bool {
	if cluster == nil {
		return false
	}
	created := cluster.GetCreationTimestamp()
	features, _ := status["featureSummaries"].([]any)
	if created.IsZero() || len(features) == 0 {
		return false
	}
	for _, item := range features {
		feature, _ := item.(map[string]any)
		applied, err := time.Parse(time.RFC3339, stringField(feature, "lastAppliedTime"))
		if err != nil || !applied.Before(created.Time) {
			return false
		}
	}
	return true
}

func clusterSet(profile *unstructured.Unstructured, path ...string) sets.Set[resourceid.Ref] {
	refs, _ := clusterRefs(profile, path...)
	return refs
}

func clusterRefs(profile *unstructured.Unstructured, path ...string) (sets.Set[resourceid.Ref], int) {
	raw, _, _ := unstructured.NestedFieldNoCopy(profile.Object, path...)
	refs, _ := raw.([]any)
	out := sets.New[resourceid.Ref]()
	for _, raw := range refs {
		ref, _ := raw.(map[string]any)
		kind := cmp.Or(stringField(ref, "kind"), "SveltosCluster")
		ns := stringField(ref, "namespace")
		if profile.GetNamespace() != "" && path[0] == "spec" {
			ns = profile.GetNamespace()
		}
		out.Insert(resourceid.NewRef(clusterGroups[kind], kind, cmp.Or(ns, profile.GetNamespace()), stringField(ref, "name")))
	}
	return out, len(refs)
}

// A new pass can rebuild both lists without changing the profile. Equality
// shows the current version, but defaults and rewritten namespaces can hide it.
func nonemptySpec(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			if field := nonemptySpec(item); field != nil {
				out[key] = field
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		if len(v) == 0 {
			return nil
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = nonemptySpec(item)
		}
		return out
	case string:
		if v == "" {
			return nil
		}
	}
	return value
}

type rolloutPass struct {
	*Rollout
	canStart          bool
	updated, updating sets.Set[resourceid.Ref]
	mode              string
	spec              any
}

func activeRollout(profile *unstructured.Unstructured, matches sets.Set[resourceid.Ref]) *rolloutPass {
	if profile == nil || profile.GetDeletionTimestamp() != nil || profileHold(profile) != "" {
		return nil
	}
	spec, _ := profile.Object["spec"].(map[string]any)
	if spec["maxUpdate"] == nil {
		return nil
	}
	maxUpdate := intstr.Parse(fmt.Sprint(spec["maxUpdate"]))
	if text, ok := spec["maxUpdate"].(string); ok {
		// Sveltos reads every string as a percentage, so "2" means 2%.
		maxUpdate = intstr.FromString(strings.TrimSuffix(text, "%") + "%")
	}
	limit, err := intstr.GetScaledValueFromIntOrPercent(&maxUpdate, len(matches), true)
	if err != nil || limit <= 0 {
		return nil
	}
	for _, list := range []string{"updatedClusters", "updatingClusters"} {
		if hash, _, _ := unstructured.NestedString(profile.Object, "status", list, "hash"); hash != "" {
			updated := clusterSet(profile, "status", "updatedClusters", "clusters").Intersection(matches)
			updating := clusterSet(profile, "status", "updatingClusters", "clusters").Intersection(matches)
			return &rolloutPass{Rollout: &Rollout{Limit: limit, Updated: len(updated), Updating: len(updating)},
				updated: updated, updating: updating, mode: stringField(spec, "syncMode"), spec: nonemptySpec(spec)}
		}
	}
	return nil
}

func (w *rolloutPass) position(target resourceid.Ref, cluster, summary *unstructured.Unstructured, row *Result, failedSync bool) {
	if w == nil || w.updated.Has(target) {
		return
	}
	holding := w.updating.Has(target)
	if holding && clusterHold(target.Kind, cluster) == clusterPaused {
		w.updating.Delete(target)
		w.Updating = len(w.updating)
		w.Waiting++
		return
	}
	if row.State == "No access" || row.State == "Unavailable" {
		if !holding {
			w.Unreadable++
		}
		return
	}
	if holding {
		if row.State != "Delivered" && row.State != "Delivered earlier" {
			row.RolloutNote = "Holding a rollout slot."
		}
		return
	}
	// A failed write can leave an identical snapshot, but it did not acquire a new slot.
	if failedSync {
		w.Waiting++
		return
	}
	if summary != nil {
		snapshot, _, _ := unstructured.NestedFieldNoCopy(summary.Object, "spec", "clusterProfileSpec")
		if w.mode == "OneTime" || snapshot != nil && reflect.DeepEqual(w.spec, nonemptySpec(snapshot)) {
			w.Updated++
			return
		}
		row.waitingForSlot = true
		row.RolloutNote = "Waiting for its turn. This result may be from the previous version."
		row.earlier = true
		if row.State == "Delivered" {
			row.State = "Delivered earlier"
		}
	} else {
		row.waitingForSlot = true
		row.Reason = strings.TrimSpace(clusterHold(target.Kind, cluster) + " Waiting for its turn.")
	}
	w.Waiting++
	w.canStart = w.canStart || rolloutCandidate(cluster)
}

func rolloutCandidate(cluster *unstructured.Unstructured) bool {
	if cluster == nil {
		return true
	}
	if pausedTarget(cluster) || notReady(cluster) != "" {
		return false
	}
	if cluster.GetKind() == "Cluster" {
		return true
	}
	status, _ := cluster.Object["status"].(map[string]any)
	spec, _ := cluster.Object["spec"].(map[string]any)
	return spec["pullMode"] == true || status["connectionStatus"] != "Down"
}

func (w *rolloutPass) explain(rows []Result) {
	if !w.canStart || w.Updating < w.Limit {
		return
	}
	var names []string
	unread := false
	for _, row := range rows {
		if !w.updating.Has(row.Target) {
			continue
		}
		switch row.State {
		case "No access", "Unavailable":
			unread = true
		case "Failed", "In conflict", "Blocked", "Paused":
		default:
			if w.mode != "DryRun" {
				return
			}
		}
		names = append(names, row.Target.Namespace+"/"+row.Target.Name)
	}
	if len(names) != w.Updating {
		return
	}
	if unread {
		w.Message = "Radar can’t tell whether the rollout is stuck because it can’t read every updating cluster’s result."
		return
	}
	w.stalled = w.updating
	slices.Sort(names)
	switch {
	case w.mode == "DryRun":
		w.Message = "A dry run never frees its slot, so the other clusters get no preview. Remove the update limit to preview them all."
	case len(names) == 1:
		w.Message = "The update on " + names[0] + " is stuck. Other clusters wait until it succeeds or you pause that cluster."
	default:
		if len(names) > 3 {
			names = append(names[:3], fmt.Sprintf("%d more", len(names)-3))
		}
		w.Message = "The rollout is stuck on " + strings.Join(names, ", ") + ". Other clusters wait until enough of these updates succeed or you pause those clusters."
	}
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

const clusterPaused = "The cluster is paused."

func clusterHold(kind string, cluster *unstructured.Unstructured) string {
	if kind != "SveltosCluster" {
		return ""
	}
	if cluster != nil {
		if paused, _, _ := unstructured.NestedBool(cluster.Object, "spec", "paused"); paused {
			return clusterPaused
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

type DriftReport struct {
	Detected  string
	Objects   []string
	Queued    bool
	Truncated bool
}

func (r DriftReport) Preview(limit int) string {
	if len(r.Objects) == 0 {
		return "object not recorded"
	}
	label := strings.Join(r.Objects[:min(limit, len(r.Objects))], ", ")
	if r.Truncated {
		return label + " (partial list)"
	}
	if n := len(r.Objects) - limit; n > 0 {
		return fmt.Sprintf("%s and %d more", label, n)
	}
	return label
}

func LatestDrifts(summary *unstructured.Unstructured) map[string]DriftReport {
	status, _ := summary.Object["status"].(map[string]any)
	releases, _ := status["helmReleaseSummaries"].([]any)
	helmPending := slices.ContainsFunc(releases, func(item any) bool {
		release, _ := item.(map[string]any)
		return release["status"] == "Managing" && release["needsRedeploy"] == true
	})
	items, _ := status["featureSummaries"].([]any)
	mode, _, _ := unstructured.NestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode")
	reports := map[string]DriftReport{}
	for _, item := range items {
		f, _ := item.(map[string]any)
		history, _ := f["driftHistory"].(map[string]any)
		when := stringField(history, "lastDetectedTime")
		if when == "" {
			continue
		}
		// Sveltos clears the hash to make a feature deploy again, after drift or when another profile takes over its objects.
		truncated, _ := history["truncated"].(bool)
		queued := f["status"] == "Provisioning" && f["hash"] == nil || f["featureID"] == "Helm" && helmPending && !removingFeature(stringField(f, "status"))
		report := DriftReport{Detected: when, Truncated: truncated, Queued: mode != "DryRun" && queued}
		resources, _ := history["resources"].([]any)
		for _, raw := range resources {
			r, _ := raw.(map[string]any)
			if r["detectedTime"] == when {
				ref := resourceid.NewRef(stringField(r, "group"), stringField(r, "kind"), stringField(r, "namespace"), stringField(r, "name"))
				report.Objects = append(report.Objects, ref.String())
			}
		}
		reports[stringField(f, "featureID")] = report
	}
	return reports
}

// ResultsFor joins reads authorized by the caller. A missing key denies access, false means unsynced, and "" covers all namespaces.
func ResultsFor(page *unstructured.Unstructured, summaries []*unstructured.Unstructured, loaded map[string]bool, profiles map[types.UID]*unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured) *Results {
	return (*Targeting)(nil).ResultsFor(page, summaries, loaded, profiles, clusters)
}

func (t *Targeting) ResultsFor(page *unstructured.Unstructured, summaries []*unstructured.Unstructured, loaded map[string]bool, profiles map[types.UID]*unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured) *Results {
	changes := newResumeChanges(page)
	idx := reverseIndex{profiles: profiles}
	if IsManagedCluster(page) {
		idx = indexProfiles(profiles)
	}
	idx.detail = true
	out := resultsFor(page, summaries, loaded, idx, clusters, changes)
	if changes != nil {
		out.Resume = changes.ResumePreview
	}
	if t != nil && !out.Unavailable {
		t.Explain(out, page, profiles, clusters)
	}
	if changes != nil {
		changes.finish(out.Rows, clusters, loaded)
	}
	return out
}

type reverseIndex struct {
	detail    bool
	profiles  map[types.UID]*unstructured.Unstructured
	byCluster map[resourceid.Ref][]*unstructured.Unstructured
	matches   map[types.UID]sets.Set[resourceid.Ref]
	waves     map[types.UID]*rolloutPass
	failures  map[types.UID]map[resourceid.Ref]TargetFailure
}

func indexProfiles(profiles map[types.UID]*unstructured.Unstructured) reverseIndex {
	idx := reverseIndex{
		failures:  map[types.UID]map[resourceid.Ref]TargetFailure{},
		profiles:  profiles,
		byCluster: map[resourceid.Ref][]*unstructured.Unstructured{},
		matches:   map[types.UID]sets.Set[resourceid.Ref]{},
		waves:     map[types.UID]*rolloutPass{},
	}
	for uid, p := range profiles {
		matches := clusterSet(p, "status", "matchingClusters")
		idx.failures[uid] = failedClusters(p)
		idx.matches[uid], idx.waves[uid] = matches, activeRollout(p, matches)
		for target := range matches {
			idx.byCluster[target] = append(idx.byCluster[target], p)
		}
	}
	return idx
}

func summaryCluster(u *unstructured.Unstructured) resourceid.Ref {
	spec, _ := u.Object["spec"].(map[string]any)
	kind := map[string]string{"Sveltos": "SveltosCluster", "Capi": "Cluster"}[stringField(spec, "clusterType")]
	return resourceid.NewRef(clusterGroups[kind], kind, stringField(spec, "clusterNamespace"), stringField(spec, "clusterName"))
}

func IsManagedCluster(page *unstructured.Unstructured) bool {
	group, ok := clusterGroups[page.GetKind()]
	return ok && resourceid.GroupFromAPIVersion(page.GetAPIVersion()) == group
}

func resultsFor(page *unstructured.Unstructured, summaries []*unstructured.Unstructured, loaded map[string]bool, idx reverseIndex, clusters map[resourceid.Ref]*unstructured.Unstructured, changes *resumeChanges) *Results {
	out := &Results{Rows: []Result{}}
	reverse := IsManagedCluster(page)
	var lookups []deliveryLookup
	targets := sets.New[resourceid.Ref]()
	pending := map[resourceid.Ref]Result{}

	coverage := summaryCoverage(loaded)
	out.Unavailable = reverse && !coverage.available(page.GetNamespace())
	matches := clusterSet(page, "status", "matchingClusters")
	wave := activeRollout(page, matches)
	failures := failedClusters(page)
	unsent := func(row *Result, profile *unstructured.Unstructured, failure TargetFailure) {
		mode := ""
		if coverage.available(failure.Target.Namespace) {
			mode, _, _ = unstructured.NestedString(profile.Object, "spec", "syncMode")
		}
		failure.describe(row, profile, mode)
	}
	if reverse {
		target := resourceid.NewRef(clusterGroups[page.GetKind()], page.GetKind(), page.GetNamespace(), page.GetName())
		for _, profile := range idx.byCluster[target] {
			row := Result{Target: resourceid.NewRef(ConfigGroup, profile.GetKind(), profile.GetNamespace(), profile.GetName()), State: "Pending"}
			failure, failed := idx.failures[profile.GetUID()][target]
			if failed && !failure.retrying {
				unsent(&row, profile, failure)
			} else if out.Unavailable {
				continue
			}
			idx.waves[profile.GetUID()].position(target, page, nil, &row, failed)
			row.Reason = cmp.Or(row.Reason, "Sveltos hasn’t recorded a result yet.")
			pending[row.Target] = row
		}
	}
	for target := range matches {
		row := Result{Target: target, State: "Pending", Reason: "Sveltos hasn’t recorded a result yet."}
		_, all := loaded[""]
		if failure, failed := failures[target]; failed && !failure.retrying {
			unsent(&row, page, failure)
		} else if _, allowed := loaded[target.Namespace]; !allowed && !all {
			row.State, row.Reason = "No access", "You don’t have access to results in this namespace."
		} else if !coverage.available(target.Namespace) {
			row.State, row.Reason = "Unavailable", "Radar hasn’t loaded results for this namespace."
		} else if hold := clusterHold(target.Kind, clusters[target]); hold != "" {
			row.Reason = hold + " " + row.Reason
		}
		pending[target] = row
	}
	for _, u := range summaries {
		spec, _ := u.Object["spec"].(map[string]any)
		target := summaryCluster(u)
		ns, kind := u.GetNamespace(), target.Kind
		if ns != target.Namespace || !coverage.available(ns) || target.Name == "" || kind == "" ||
			reverse && (kind != page.GetKind() || ns != page.GetNamespace() || target.Name != page.GetName()) {
			continue
		}
		summary := resourceid.NewRef(ConfigGroup, "ClusterSummary", ns, u.GetName())
		row := Result{ClusterSummary: &summary}
		profile, cluster := page, clusters[target]
		if owner := profileOwner(u); owner.UID != "" {
			ownerNS := ns
			if owner.Kind == "ClusterProfile" {
				ownerNS = ""
			}
			if reverse {
				profile, cluster = idx.profiles[owner.UID], page
				row.Target = resourceid.NewRef(ConfigGroup, owner.Kind, ownerNS, owner.Name)
			} else if page.GetUID() == owner.UID && page.GetKind() == owner.Kind && page.GetName() == owner.Name && ownerNS == page.GetNamespace() {
				row.Target = target
			}
		}
		if row.Target.Name == "" {
			continue
		}
		matched := matches.Has(target)
		failure, failedSync := failures[target]
		delete(pending, row.Target)
		if reverse {
			matched, wave = true, nil
			if profile != nil {
				failure, failedSync = idx.failures[profile.GetUID()][target]
				matched, wave = idx.matches[profile.GetUID()].Has(target), idx.waves[profile.GetUID()]
			}
		}
		row.OutsideMatch = !matched
		if changes != nil && matched && u.GetDeletionTimestamp() == nil {
			changes.summaries[target] = u
		}
		status, _ := u.Object["status"].(map[string]any)
		facts := DescribeObject(u)
		mode, _, _ := unstructured.NestedString(spec, "clusterProfileSpec", "syncMode")
		if reverse {
			row.SyncMode = mode
			// Sveltos can retain Managing entries through teardown.
			if matched && u.GetDeletionTimestamp() == nil && !removingFeature(facts.Features["Helm"]) {
				row.Releases = managedReleases(status)
			}
		}
		state, reason := facts.SummaryResult(u)
		row.State = state
		switch row.State {
		case "Delivered", "Dry run":
			// The page header already shows what holds the page's own object.
			var shown string
			if shown, reason = profileHold(profile), clusterHold(kind, cluster); reverse {
				shown, reason = reason, shown
			}
			if row.State == "Dry run" {
				break
			}
			var desired string
			if profile != nil {
				desired, _, _ = unstructured.NestedString(profile.Object, "spec", "syncMode")
			}
			if appliedBeforeRegistration(cluster, status) {
				row.State = "Delivered earlier"
				reason = strings.TrimSpace("Last applied before this cluster was registered again. Check that it’s still installed. " + reason)
			} else if !matched || shown != "" || reason != "" || desired == "DryRun" {
				row.State = "Delivered earlier"
			} else if reverse && desired == "OneTime" {
				reason = "Later profile edits don’t reach this cluster."
			}
		}
		row.Reason = resultReason(reason)
		if matched {
			failedSync = failedSync && u.GetDeletionTimestamp() == nil
			if !reverse && mode != "DryRun" {
				features, _ := status["featureSummaries"].([]any)
				for _, item := range features {
					feature, _ := item.(map[string]any)
					if feature["status"] == "Provisioned" {
						applied, err := time.Parse(time.RFC3339, stringField(feature, "lastAppliedTime"))
						if err == nil && applied.After(out.lastApplied) {
							out.lastApplied = applied
						}
					}
				}
			}
			row.liveSummary = mode != "DryRun" && !failedSync
			if failedSync {
				failure.describe(&row, profile, cmp.Or(mode, "Continuous"))
			}
			wave.position(target, cluster, u, &row, failedSync)
		}
		if row.State == "Paused" || row.State == "In progress" {
			reports := LatestDrifts(u)
			var changes []string
			for _, id := range slices.Sorted(maps.Keys(reports)) {
				if report := reports[id]; report.Queued {
					changes = append(changes, report.Preview(1))
				}
			}
			if len(changes) > 0 {
				row.Reason = strings.TrimSpace("Last changed on the cluster: " + strings.Join(changes, "; ") + ". Redeploy pending. " + row.Reason)
			}
		}
		saved, _ := spec["clusterProfileSpec"].(map[string]any)
		if idx.detail && !failedSync {
			lookup := row.State == "Blocked" || facts.problem.conflict || facts.problem.failed
			if u.GetDeletionTimestamp() != nil {
				delay := facts.Dependencies
				lookup = strings.HasSuffix(delay, cleanupDelay)
				if lookup || strings.Contains(delay, " is replacing this profile on this cluster but ") {
					row.Reason = resultReason(strings.TrimSpace(delay + ". " + row.Reason))
				}
			}
			if lookup {
				targets.Insert(target)
				lookups = append(lookups, deliveryLookup{row: len(out.Rows), summary: u, facts: facts, saved: saved})
			}
		}
		if row.OutsideMatch {
			if note := departureRule(profile, u, saved); note != "" {
				if row.Reason != "" && !strings.HasSuffix(row.Reason, ".") {
					row.Reason += "."
				}
				row.Reason = strings.TrimSpace(row.Reason + " " + note)
			}
		}
		out.Rows = append(out.Rows, row)
	}
	if len(lookups) > 0 {
		deliveries := indexDeliveries(targets, summaries, loaded, idx.profiles)
		for _, lookup := range lookups {
			deliveries.blockers(&out.Rows[lookup.row], lookup.summary, lookup.facts, lookup.saved)
		}
	}
	for target, row := range pending {
		if !reverse {
			_, failed := failures[target]
			wave.position(target, clusters[target], nil, &row, failed)
		}
		out.Rows = append(out.Rows, row)
	}
	if !reverse && wave != nil && (wave.Waiting > 0 || wave.Unreadable > 0) {
		wave.explain(out.Rows)
		out.Rollout = wave.Rollout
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

func (r Result) HasDeliveryProblem() bool {
	rank, known := deliveryOrder[r.State]
	return known && rank <= deliveryOrder["Dry run failed"]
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

// DeliveryTarget is a cluster a profile keeps delivering to, with its delivery state there and the Helm releases it manages.
type DeliveryTarget struct {
	State    string           `json:"state"`
	Cluster  resourceid.Ref   `json:"cluster"`
	Releases []ManagedRelease `json:"releases,omitempty"`
}

func deliveryTargets(page *unstructured.Unstructured, rows []Result, summaries []*unstructured.Unstructured, loaded summaryCoverage) []DeliveryTarget {
	if mode, _, _ := unstructured.NestedString(page.Object, "spec", "syncMode"); mode == "DryRun" || page.GetDeletionTimestamp() != nil {
		return nil
	}
	byRef := map[resourceid.Ref]*unstructured.Unstructured{}
	for _, summary := range summaries {
		byRef[resourceid.NewRef(ConfigGroup, "ClusterSummary", summary.GetNamespace(), summary.GetName())] = summary
	}
	var out []DeliveryTarget
	for _, row := range rows {
		if row.OutsideMatch || !loaded.available(row.Target.Namespace) {
			continue
		}
		target := DeliveryTarget{Cluster: row.Target, State: row.State}
		if row.ClusterSummary != nil {
			summary := byRef[*row.ClusterSummary]
			mode, _, _ := unstructured.NestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode")
			if mode == "DryRun" || summary.GetDeletionTimestamp() != nil {
				continue
			}
			if status, _ := summary.Object["status"].(map[string]any); !removingFeature(DescribeObject(summary).Features["Helm"]) {
				target.Releases = managedReleases(status)
			}
		}
		out = append(out, target)
	}
	return out
}

// DeliveryRollup is what a list row shows of its results. Counts covers current matches.
// Partial marks a cluster whose profiles or results weren't all readable. A profile counts its unreadable clusters instead.
type DeliveryRollup struct {
	LastApplied      string          `json:"lastApplied,omitempty"`
	State            string          `json:"state"`
	Worst            string          `json:"worst"`
	Reason           string          `json:"reason,omitempty"`
	Counts           map[string]int  `json:"counts"`
	Partial          bool            `json:"partial,omitempty"`
	Target           *resourceid.Ref `json:"target,omitempty"`
	TargetState      string          `json:"targetState,omitempty"`
	Multiple         bool            `json:"multiple,omitempty"`
	PreviousResult   bool            `json:"previousResult,omitempty"`
	SuspensionReason string          `json:"suspensionReason,omitempty"`
	RolloutStuck     bool            `json:"rolloutStuck,omitempty"`
	// Targets is set only on request: it grows with every cluster.
	Targets []DeliveryTarget `json:"targets,omitempty"`
}

func ClusterRollups(pages, summaries []*unstructured.Unstructured, loaded map[string]bool, profiles map[types.UID]*unstructured.Unstructured, read ReadCoverage) map[types.UID]DeliveryRollup {
	idx := indexProfiles(profiles)
	byCluster := map[resourceid.Ref][]*unstructured.Unstructured{}
	for _, summary := range summaries {
		target := summaryCluster(summary)
		byCluster[target] = append(byCluster[target], summary)
	}
	out := make(map[types.UID]DeliveryRollup, len(pages))
	for _, page := range pages {
		target := resourceid.NewRef(clusterGroups[page.GetKind()], page.GetKind(), page.GetNamespace(), page.GetName())
		results := resultsFor(page, byCluster[target], loaded, idx, nil, nil)
		entry, _ := results.rollup()
		if facts := DescribeObject(page); facts != nil {
			entry.State = facts.State
		}
		if results.Unavailable {
			entry.Worst, entry.Partial = cmp.Or(entry.Worst, "Unavailable"), true
		} else if !read.allProfiles(page.GetNamespace()) {
			entry.Worst, entry.Partial = cmp.Or(entry.Worst, "No access"), true
		}
		out[page.GetUID()] = entry
	}
	return out
}

// Radar Hub reads at most 4 MiB of a list, and the profiles need part of that. Past this size the list leaves all targets out.
const maxDeliveryTargetBytes = 3 << 19

// ProfileRollups takes the same authorized reads as ResultsFor.
func ProfileRollups(pages, summaries []*unstructured.Unstructured, loaded map[string]bool, clusters map[resourceid.Ref]*unstructured.Unstructured, targets bool) map[types.UID]DeliveryRollup {
	targetBytes := 0
	byOwner := map[types.UID][]*unstructured.Unstructured{}
	for _, summary := range summaries {
		uid := profileOwner(summary).UID
		byOwner[uid] = append(byOwner[uid], summary)
	}
	out := make(map[types.UID]DeliveryRollup, len(pages))
	for _, page := range pages {
		results := resultsFor(page, byOwner[page.GetUID()], loaded, reverseIndex{}, clusters, nil)
		entry, problem := results.rollup()
		entry.State = DescribeObject(page).State
		if !results.lastApplied.IsZero() {
			entry.LastApplied = results.lastApplied.UTC().Format(time.RFC3339Nano)
		}
		if targets && targetBytes <= maxDeliveryTargetBytes {
			entry.Targets = deliveryTargets(page, results.Rows, byOwner[page.GetUID()], loaded)
			encoded, _ := json.Marshal(entry.Targets)
			targetBytes += len(encoded)
		}
		if entry.State == "Suspended" {
			status, _ := page.Object["status"].(map[string]any)
			entry.SuspensionReason = resultReason(stringField(status, "suspensionReason"))
		}
		if problem != nil {
			entry.Target = &problem.Target
			entry.TargetState = problem.State
			mode, _, _ := unstructured.NestedString(page.Object, "spec", "syncMode")
			entry.PreviousResult = entry.State == "Paused" || entry.State == "Suspended" || (mode == "DryRun" && problem.liveSummary) || problem.earlier
		}
		entry.State = DescribeForDisplay(page).State
		out[page.GetUID()] = entry
	}
	if targetBytes > maxDeliveryTargetBytes {
		for uid, entry := range out {
			entry.Targets = nil
			out[uid] = entry
		}
	}
	return out
}

func (r *Results) Rollup() (map[string]int, string) {
	entry, _ := r.rollup()
	return entry.Counts, entry.Worst
}

func (r *Results) rollup() (DeliveryRollup, *Result) {
	entry := DeliveryRollup{Counts: map[string]int{}}
	var problem *Result
	entry.RolloutStuck = r.Rollout != nil && len(r.Rollout.stalled) > 0
	for i := range r.Rows {
		row := &r.Rows[i]
		if row.OutsideMatch {
			continue
		}
		entry.Counts[row.State]++
		entry.Worst = cmp.Or(entry.Worst, row.State)
		switch row.State {
		case "Paused":
			if !entry.RolloutStuck {
				continue
			}
			fallthrough
		case "Failed", "In conflict", "Would conflict", "Dry run failed", "Blocked":
			if entry.RolloutStuck && !r.Rollout.stalled.Has(row.Target) {
				continue
			}
			entry.Multiple = entry.Multiple || problem != nil && row.Target != problem.Target
			if problem == nil || problem.earlier && !row.earlier {
				problem = row
				entry.Reason = row.Reason
			}
		}
	}
	return entry, problem
}

func SummaryRefs(u *unstructured.Unstructured) (profile, cluster resourceid.Ref) {
	owner := profileOwner(u)
	if owner.Name != "" {
		ns := u.GetNamespace()
		if owner.Kind == "ClusterProfile" {
			ns = ""
		}
		profile = resourceid.NewRef(ConfigGroup, owner.Kind, ns, owner.Name)
	}
	return profile, summaryCluster(u)
}
