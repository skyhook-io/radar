package sveltos

import (
	"cmp"
	"reflect"

	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/sets"
)

type ResumePreview struct {
	ChangedFields        []string         `json:"changedFields,omitempty"`
	Pending              []PendingChange  `json:"pending,omitempty"`
	Leaving              []LeavingCluster `json:"leaving,omitempty"`
	Joining              []resourceid.Ref `json:"joining,omitempty"`
	StillPaused          int              `json:"stillPaused,omitempty"`
	Unreadable           int              `json:"unreadable,omitempty"`
	MatchesIncomplete    bool             `json:"matchesIncomplete,omitempty"`
	OmittedChanges       int              `json:"omittedChanges,omitempty"`
	Removals             []Removal        `json:"removals,omitempty"`
	OmittedRemovals      int              `json:"omittedRemovals,omitempty"`
	ComparisonIncomplete bool             `json:"comparisonIncomplete,omitempty"`
	Truncated            bool             `json:"truncated,omitempty"`
}

// LeavingCluster no longer matches. Unless KeepsResources is set, it can lose what the profile deployed.
type LeavingCluster struct {
	resourceid.Ref
	KeepsResources bool `json:"keepsResources,omitempty"`
}

// Removal is something a cluster that still matches can lose. Targets names the first few of Clusters.
type Removal struct {
	Kind      string           `json:"kind"`
	Namespace string           `json:"namespace,omitempty"`
	Name      string           `json:"name"`
	Local     bool             `json:"local,omitempty"`
	Clusters  int              `json:"clusters"`
	Targets   []resourceid.Ref `json:"targets"`
}

type sourceKey struct {
	kind, namespace, name string
	local                 bool
}

type PendingChange struct {
	FeatureID string `json:"featureID"`
	Reason    string `json:"reason"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	Change    string `json:"change,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Message   string `json:"message,omitempty"`
	Required  bool   `json:"required,omitempty"`
	Clusters  int    `json:"clusters"`
}

const (
	previewLimit        = 50
	removalTargetsLimit = 10
)

type resumeChanges struct {
	*ResumePreview
	spec      map[string]any
	fields    sets.Set[string]
	summaries map[resourceid.Ref]*unstructured.Unstructured
	removals  map[sourceKey]sets.Set[resourceid.Ref]
	counts    map[PendingChange]sets.Set[resourceid.Ref]
}

func newResumeChanges(page *unstructured.Unstructured) *resumeChanges {
	if _, paused := page.GetAnnotations()[PauseAnnotation]; !paused || IsManagedCluster(page) || page.GetDeletionTimestamp() != nil {
		return nil
	}
	spec, _ := page.Object["spec"].(map[string]any)
	return &resumeChanges{
		ResumePreview: &ResumePreview{MatchesIncomplete: true},
		spec:          comparisonSpec(spec, page.GetNamespace()),
		fields:        sets.New[string](),
		summaries:     map[resourceid.Ref]*unstructured.Unstructured{},
		removals:      map[sourceKey]sets.Set[resourceid.Ref]{},
		counts:        map[PendingChange]sets.Set[resourceid.Ref]{},
	}
}

// A Profile's management references are pinned to its namespace. Don't rewrite
// release namespaces, health check targets or namespaces inside manifests.
func comparisonSpec(spec map[string]any, ns string) map[string]any {
	out, _ := nonemptySpec(spec).(map[string]any)
	if ns == "" {
		return out
	}
	for field, raw := range out {
		entries, _ := raw.([]any)
		for _, entry := range entries {
			ref, _ := entry.(map[string]any)
			pin := func(path ...string) {
				target, found, _ := unstructured.NestedFieldNoCopy(ref, path...)
				if obj, ok := target.(map[string]any); found && ok && obj != nil {
					obj["namespace"] = ns
				}
			}
			switch field {
			case "clusterRefs", "patchesFrom":
				pin()
			case "policyRefs", "kustomizationRefs":
				pin()
				pin("remoteURL", "secretRef")
			case "templateResourceRefs":
				pin("resource")
			case "preDeployChecks", "validateHealths", "preDeleteChecks", "postDeleteChecks":
				pin("jobCheck", "jobRef")
			case "helmCharts":
				pin("registryCredentialsConfig", "credentials")
				pin("registryCredentialsConfig", "ca")
				pin("signatureVerification", "secretRef")
				pin("provenanceVerification", "keyringSecretRef")
				scheme, url, ok := strings.Cut(stringField(ref, "repositoryURL"), "://")
				if ok && slices.Contains([]string{"gitrepository", "ocirepository", "bucket"}, strings.ToLower(scheme)) {
					if _, path, ok := strings.Cut(url, "/"); ok {
						ref["repositoryURL"] = scheme + "://" + ns + "/" + path
					}
				}
			}
			if field == "helmCharts" || field == "kustomizationRefs" {
				values, _ := ref["valuesFrom"].([]any)
				for _, v := range values {
					if source, ok := v.(map[string]any); ok && source != nil {
						source["namespace"] = ns
					}
				}
			}
		}
	}
	return out
}

func compareClusters(a, b resourceid.Ref) int {
	return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
}

func pausedTarget(cluster *unstructured.Unstructured) bool {
	if cluster == nil {
		return false
	}
	_, paused := cluster.GetAnnotations()["cluster.x-k8s.io/paused"]
	spec, _ := cluster.Object["spec"].(map[string]any)
	return (cluster.GetKind() == "Cluster" && paused) || spec["paused"] == true
}

var deliveryFields = map[string]string{"policyRefs": "Resources", "kustomizationRefs": "Kustomize", "helmCharts": "Helm"}

func deploymentComplete(spec, status map[string]any) bool {
	summaries, _ := status["featureSummaries"].([]any)
	for field, id := range deliveryFields {
		entries, _ := spec[field].([]any)
		if len(entries) > 0 && !slices.ContainsFunc(summaries, func(raw any) bool {
			entry, _ := raw.(map[string]any)
			return entry["featureID"] == id && entry["status"] == "Provisioned"
		}) {
			return false
		}
	}
	return true
}

// unresolved holds entries whose object Radar can't name: templates and remote URLs.
type resumeSources struct {
	entries    map[sourceKey]bool
	unresolved sets.Set[sourceKey]
}

func indexResumeSources(spec map[string]any, namespace string) resumeSources {
	sources := resumeSources{entries: map[sourceKey]bool{}, unresolved: sets.New[sourceKey]()}
	for field := range deliveryFields {
		entries, _ := spec[field].([]any)
		for _, raw := range entries {
			entry, _ := raw.(map[string]any)
			key := sourceKey{
				kind:      stringField(entry, "kind"),
				namespace: cmp.Or(stringField(entry, "namespace"), namespace),
				name:      stringField(entry, "name"),
				local:     entry["deploymentType"] == "Local",
			}
			if field == "helmCharts" {
				key = sourceKey{kind: "HelmChart", namespace: stringField(entry, "releaseNamespace"), name: stringField(entry, "releaseName")}
			}
			if remote, _ := entry["remoteURL"].(map[string]any); remote != nil {
				key.name = stringField(remote, "url")
				sources.unresolved.Insert(key)
				continue
			}
			if strings.Contains(key.name, "{{") || strings.Contains(key.namespace, "{{") {
				sources.unresolved.Insert(key)
				continue
			}
			sources.entries[key] = entry["helmChartAction"] != "Uninstall"
		}
	}
	return sources
}

func removedSources(before, after resumeSources) sets.Set[sourceKey] {
	removed := sets.New[sourceKey]()
	for key, installed := range before.entries {
		if installed && !after.entries[key] {
			removed.Insert(key)
		}
	}
	for key, installed := range after.entries {
		// Uninstall removes a release even when this profile never installed it.
		if was, known := before.entries[key]; !installed && (was || !known) {
			removed.Insert(key)
		}
	}
	return removed
}

func (r *resumeChanges) remove(key sourceKey, ref resourceid.Ref) {
	if r.removals[key] == nil {
		r.removals[key] = sets.New[resourceid.Ref]()
	}
	r.removals[key].Insert(ref)
}

func (r *resumeChanges) collect(ref resourceid.Ref, u *unstructured.Unstructured) {
	status, _ := u.Object["status"].(map[string]any)
	snapshot, _, _ := unstructured.NestedMap(u.Object, "spec", "clusterProfileSpec")
	once := r.spec["syncMode"] == "OneTime"
	if snapshot == nil {
		r.Unreadable++
		return
	}
	if !once {
		previous := comparisonSpec(snapshot, "")
		for key := range previous {
			if r.spec[key] == nil {
				r.fields.Insert(key)
			}
		}
		for key := range r.spec {
			if !reflect.DeepEqual(r.spec[key], previous[key]) {
				r.fields.Insert(key)
			}
		}
	} else if snapshot["syncMode"] != r.spec["syncMode"] {
		r.fields.Insert("syncMode")
	}
	if r.spec["syncMode"] == "DryRun" {
		return
	}
	sources := r.spec
	if once {
		// OneTime keeps the saved mode too. An unfinished feature retries the entire deployment.
		sources = snapshot
		if sources["syncMode"] == "DryRun" || sources["syncMode"] == "OneTime" && deploymentComplete(sources, status) {
			return
		}
	}
	before := indexResumeSources(snapshot, ref.Namespace)
	after := before
	if !once {
		after = indexResumeSources(sources, ref.Namespace)
	}
	if !before.unresolved.Equal(after.unresolved) {
		r.ComparisonIncomplete = true
	}
	removed := removedSources(before, after)
	for key := range removed {
		r.remove(key, ref)
	}
	features, _ := status["pendingFeatures"].([]any)
	for _, raw := range features {
		f, _ := raw.(map[string]any)
		feature := PendingChange{
			FeatureID: stringField(f, "featureID"),
			Reason:    stringField(f, "reason"),
			Message:   resumeText(stringField(f, "message")),
		}
		items, _ := f["items"].([]any)
		if f["itemsTruncated"] == true {
			r.Truncated = true
		}
		if len(items) == 0 || feature.Message != "" {
			r.add(feature, ref)
		}
		for _, item := range items {
			m, _ := item.(map[string]any)
			change := feature
			change.Message = ""
			change.Kind, change.Name, change.Namespace = stringField(m, "kind"), stringField(m, "name"), stringField(m, "namespace")
			change.Change = stringField(m, "change")
			// Sveltos copies the release holder's conflict message into added charts.
			if change.Kind == "HelmChart" && change.Change == "Added" && stringField(m, "detail") != "" {
				change.Detail = "another profile manages this release"
			} else {
				change.Detail = resumeText(stringField(m, "detail"))
			}
			key := sourceKey{kind: change.Kind, namespace: change.Namespace, name: change.Name}
			if change.Kind == "HelmChart" && change.Change == "Removed" {
				if !after.entries[key] {
					r.remove(key, ref)
				}
				continue
			}
			if change.Detail != "referenced in templateResourceRefs" {
				// Pending items omit the deployment destination.
				local := key
				local.local = true
				if (removed.Has(key) || removed.Has(local)) && !after.entries[key] && !after.entries[local] {
					continue
				}
			}
			change.Required = change.Change == "Removed" && change.Kind != "HelmChart" && requiredSource(sources, change, ref.Namespace)
			r.add(change, ref)
		}
	}
}

// begin covers a cluster with no saved spec, where only an explicit uninstall can take something away.
func (r *resumeChanges) begin(ref resourceid.Ref) {
	if r.spec["syncMode"] == "DryRun" {
		return
	}
	for key := range removedSources(resumeSources{}, indexResumeSources(r.spec, ref.Namespace)) {
		r.remove(key, ref)
	}
}

func requiredSource(spec map[string]any, change PendingChange, clusterNamespace string) bool {
	for _, field := range []string{"policyRefs", "kustomizationRefs", "templateResourceRefs"} {
		refs, _ := spec[field].([]any)
		for _, raw := range refs {
			ref, _ := raw.(map[string]any)
			if ref["optional"] == true {
				continue
			}
			if field == "templateResourceRefs" {
				ref, _ = ref["resource"].(map[string]any)
			}
			if ref["kind"] == change.Kind && ref["name"] == change.Name && cmp.Or(stringField(ref, "namespace"), clusterNamespace) == change.Namespace {
				return true
			}
		}
	}
	return false
}

func resumeText(message string) string {
	if resourceConflictPattern.MatchString(message) || strings.Contains(message, "cannot manage chart ") || strings.Contains(message, "Currently managed by ") {
		return "Another profile manages this item."
	}
	message = SafeControllerMessage(message)
	if chars := []rune(message); len(chars) > 360 {
		return string(chars[:360]) + "…"
	}
	return message
}

func (r *resumeChanges) add(change PendingChange, ref resourceid.Ref) {
	if r.counts[change] == nil {
		r.counts[change] = sets.New[resourceid.Ref]()
	}
	r.counts[change].Insert(ref)
}

type summaryCoverage map[string]bool

func (loaded summaryCoverage) available(ns string) bool {
	return loaded[""] || loaded[ns]
}

func (r *resumeChanges) finish(rows []Result, clusters map[resourceid.Ref]*unstructured.Unstructured, loaded summaryCoverage) {
	leaving := map[resourceid.Ref]*LeavingCluster{}
	for i := range r.Leaving {
		leaving[r.Leaving[i].Ref] = &r.Leaving[i]
	}
	for _, row := range rows {
		if row.OutsideMatch {
			continue
		}
		u := r.summaries[row.Target]
		if pausedTarget(clusters[row.Target]) {
			r.StillPaused++
			continue
		}
		if gone := leaving[row.Target]; gone != nil {
			policy := stringField(r.spec, "stopMatchingBehavior")
			if r.spec["syncMode"] == "OneTime" {
				policy = ""
				if u != nil {
					policy, _, _ = unstructured.NestedString(u.Object, "spec", "clusterProfileSpec", "stopMatchingBehavior")
				}
			}
			gone.KeepsResources = r.spec["syncMode"] == "DryRun" || policy == "LeavePolicies"
			continue
		}
		if !loaded.available(row.Target.Namespace) {
			r.Unreadable++
		}
		if u != nil {
			r.collect(row.Target, u)
		} else {
			r.begin(row.Target)
		}
	}
	for _, ref := range r.Joining {
		r.begin(ref)
	}
	r.fields.Delete("clusterRefs", "clusterSelector", "setRefs")
	r.ChangedFields = sets.List(r.fields)
	for key, targets := range r.removals {
		refs := targets.UnsortedList()
		slices.SortFunc(refs, compareClusters)
		r.Removals = append(r.Removals, Removal{
			Kind: key.kind, Namespace: key.namespace, Name: key.name, Local: key.local,
			Clusters: len(refs), Targets: refs[:min(len(refs), removalTargetsLimit)],
		})
	}
	slices.SortFunc(r.Removals, func(a, b Removal) int {
		if a.Local != b.Local {
			if a.Local {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Clusters, a.Clusters), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	if len(r.Removals) > previewLimit {
		r.OmittedRemovals = len(r.Removals) - previewLimit
		r.Removals = r.Removals[:previewLimit]
	}
	for change, targets := range r.counts {
		change.Clusters = len(targets)
		r.Pending = append(r.Pending, change)
	}
	slices.SortFunc(r.Pending, func(a, b PendingChange) int {
		if a.Required != b.Required {
			if a.Required {
				return -1
			}
			return 1
		}
		return cmp.Or(
			cmp.Compare(b.Clusters, a.Clusters),
			cmp.Compare(a.FeatureID, b.FeatureID),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Namespace, b.Namespace),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Change, b.Change),
			cmp.Compare(a.Detail, b.Detail),
			cmp.Compare(a.Reason, b.Reason),
			cmp.Compare(a.Message, b.Message),
		)
	})
	if limit := previewLimit - len(r.Removals); len(r.Pending) > limit {
		r.OmittedChanges = len(r.Pending) - limit
		r.Pending = r.Pending[:limit]
	}
}
