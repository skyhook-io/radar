package sveltos

import (
	"cmp"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type Classification struct {
	Clusters           []ClusterResult `json:"clusters,omitempty"`
	Labels             []*ClusterLabel `json:"labels,omitempty"`
	ClustersIncomplete bool            `json:"clustersIncomplete,omitempty"`
	OwnersIncomplete   bool            `json:"ownersIncomplete,omitempty"`
	OmittedLabels      int             `json:"omittedLabels,omitempty"`
	ReportsIncomplete  bool            `json:"reportsIncomplete,omitempty"`
	OmittedClusters    int             `json:"omittedClusters,omitempty"`
	Failure            string          `json:"failure,omitempty"`
}

type ClusterResult struct {
	matches        bool
	Cluster        resourceid.Ref  `json:"cluster"`
	Unchecked      bool            `json:"unchecked,omitempty"`
	State          string          `json:"state"`
	Reason         string          `json:"reason,omitempty"`
	VerifiedLabels int             `json:"verifiedLabels,omitempty"`
	Labels         []ReportedLabel `json:"labels,omitempty"`
	OmittedLabels  int             `json:"omittedLabels,omitempty"`
}

type ClusterLabel struct {
	Key             string          `json:"key"`
	Current         *string         `json:"current,omitempty"`
	Owner           *resourceid.Ref `json:"owner,omitempty"`
	Expected        *string         `json:"expected,omitempty"`
	Requests        []LabelRequest  `json:"requests,omitempty"`
	OmittedRequests int             `json:"omittedRequests,omitempty"`
}

type LabelRequest struct {
	Classifier resourceid.Ref `json:"classifier"`
	Value      string         `json:"value"`
}

type ReportedLabel struct {
	Key       string          `json:"key"`
	Current   *string         `json:"current,omitempty"`
	Requested *string         `json:"requested,omitempty"`
	State     string          `json:"state"`
	Holder    *resourceid.Ref `json:"holder,omitempty"`
}

const detailLimit = 200

func IsClassifierReport(group, resource string) bool {
	return group == ClusterGroup && (resource == "classifierreports" || resource == "managementclusterclassifierreports")
}

func IsClassifier(kind string) bool {
	return kind == "Classifier" || kind == "ManagementClusterClassifier"
}

func objectRef(u *unstructured.Unstructured) resourceid.Ref {
	return resourceid.NewRef(resourceid.GroupFromAPIVersion(u.GetAPIVersion()), u.GetKind(), u.GetNamespace(), u.GetName())
}

func IndexObjects(items []*unstructured.Unstructured) map[resourceid.Ref]*unstructured.Unstructured {
	out := make(map[resourceid.Ref]*unstructured.Unstructured, len(items))
	for _, item := range items {
		out[objectRef(item)] = item
	}
	return out
}

func reportSource(report *unstructured.Unstructured) resourceid.Ref {
	kind := "Classifier"
	if report.GetKind() == "ManagementClusterClassifierReport" {
		kind = "ManagementClusterClassifier"
	}
	name, _, _ := unstructured.NestedString(report.Object, "spec", "classifierName")
	return resourceid.NewRef(ClusterGroup, kind, "", name)
}

func controllerReason(message string) string {
	safe := []rune(SafeControllerMessage(message))
	if len(safe) > 512 {
		return string(safe[:512]) + "…"
	}
	return string(safe)
}

func reportState(report *unstructured.Unstructured) (string, string) {
	if report.GetKind() == "ManagementClusterClassifierReport" {
		return "Matched", ""
	}
	status, _ := report.Object["status"].(map[string]any)
	if msg := stringField(status, "agentFailureMessage"); msg != "" {
		return "Failed", controllerReason(msg)
	}
	deployment := stringField(status, "deploymentStatus")
	failure := controllerReason(stringField(status, "failureMessage"))
	if deployment == "Provisioning" {
		if strings.Contains(failure, "paused or not ready") {
			return "Not evaluated", "The cluster is paused or isn’t ready."
		}
		if failure == "" {
			return "Not evaluated", ""
		}
	}
	if failure != "" || strings.HasPrefix(deployment, "Failed") {
		return "Failed", failure
	}
	match, found, _ := unstructured.NestedBool(report.Object, "spec", "match")
	if deployment != "Provisioned" || !found {
		return "Not evaluated", ""
	}
	if match {
		return "Matched", ""
	}
	return "No match reported", ""
}

// Sveltos acts on the last match until a new evaluation succeeds.
func lastMatched(report *unstructured.Unstructured) bool {
	match, _, _ := unstructured.NestedBool(report.Object, "spec", "match")
	return match || report.GetKind() == "ManagementClusterClassifierReport"
}

func labelHolder(message string, owners map[resourceid.Ref]*unstructured.Unstructured) *resourceid.Ref {
	words := strings.Fields(SafeControllerMessage(message))
	if len(words) < 4 || words[0] != "classifier" || words[2] != "currently" || !strings.HasPrefix(words[3], "manage") {
		return nil
	}
	name, mgmt := strings.CutPrefix(words[1], "mgmt:")
	kind := "Classifier"
	if mgmt {
		kind = "ManagementClusterClassifier"
	}
	ref := resourceid.NewRef(ClusterGroup, kind, "", name)
	if owner := owners[ref]; owner == nil || owner.GetDeletionTimestamp() != nil {
		return nil
	}
	return &ref
}

func classifierLabels(owner *unstructured.Unstructured) map[string]string {
	desired, _, _ := unstructured.NestedSlice(owner.Object, "spec", "classifierLabels")
	values := map[string]string{}
	for _, v := range desired {
		label, _ := v.(map[string]any)
		values[stringField(label, "key")] = stringField(label, "value")
	}
	return values
}

func reportedLabels(report *unstructured.Unstructured, values map[string]string, cluster *unstructured.Unstructured, owners map[resourceid.Ref]*unstructured.Unstructured) []ReportedLabel {
	var current map[string]string
	if cluster != nil {
		current = cluster.GetLabels()
	}
	var rows []ReportedLabel
	matched := lastMatched(report)
	managed, _, _ := unstructured.NestedStringSlice(report.Object, "status", "managedLabels")
	for _, key := range managed {
		value, defined := values[key]
		actual, present := current[key]
		state := "Managed"
		switch {
		case !defined:
			state = "No longer requested"
		case cluster == nil:
			state = "Unchecked"
		case !matched && actual != value:
			// Sveltos removes the label before it clears this list.
			continue
		case !present:
			state = "Missing"
		case actual != value:
			state = "Value changed"
		}
		entry := ReportedLabel{Key: key, State: state}
		if present {
			entry.Current = &actual
		}
		if defined && cluster != nil && (!present || actual != value) {
			entry.Requested = &value
		}
		rows = append(rows, entry)
	}
	if !matched {
		return rows
	}
	blocked, _, _ := unstructured.NestedSlice(report.Object, "status", "unmanagedLabels")
	for _, v := range blocked {
		item, _ := v.(map[string]any)
		key := stringField(item, "key")
		message := stringField(item, "failureMessage")
		state := "Blocked"
		if _, requested := values[key]; !requested {
			state = "No longer requested"
		}
		entry := ReportedLabel{Key: key, State: state, Holder: labelHolder(message, owners)}
		if actual, present := current[key]; present {
			entry.Current = &actual
		}
		if value, defined := values[key]; defined {
			entry.Requested = &value
		}
		rows = append(rows, entry)
	}
	return rows
}

func (r ClusterResult) problem() bool {
	if r.State == "Not evaluated" {
		return false
	}
	if r.State == "Failed" {
		return true
	}
	for _, l := range r.Labels {
		switch l.State {
		case "Blocked", "Missing", "Value changed":
			return true
		}
	}
	return false
}

func (r ClusterResult) priority() int {
	switch {
	case r.problem():
		return 0
	case r.matches:
		return 1
	case r.State == "No match reported":
		return 2
	default:
		return 3
	}
}

func clusterResult(report *unstructured.Unstructured, values map[string]string, cluster *unstructured.Unstructured, owners map[resourceid.Ref]*unstructured.Unstructured) ClusterResult {
	state, reason := reportState(report)
	row := ClusterResult{
		Cluster: summaryCluster(report), Unchecked: cluster == nil, State: state, Reason: reason, matches: lastMatched(report),
		Labels: reportedLabels(report, values, cluster, owners),
	}
	if !row.matches {
		return row
	}
	stale := state != "Matched"
	if stale {
		row.Reason = strings.TrimSpace("The last result matched, so Sveltos keeps its labels. " + reason)
	}

	for _, l := range row.Labels {
		if stale {
			if l.State == "Managed" {
				row.VerifiedLabels++
			}
			continue
		}
		switch l.State {
		case "Blocked":
			if row.State == "Matched" || row.State == "Labeled" {
				row.State = "Label held"
			}
		case "Missing", "Value changed":
			row.State = l.State
		case "Managed":
			row.VerifiedLabels++
			if row.State == "Matched" {
				row.State = "Labeled"
			}
		}
	}
	return row
}

func classifierFailure(page *unstructured.Unstructured) string {
	if page.GetKind() != "ManagementClusterClassifier" {
		return ""
	}
	msg, _, _ := unstructured.NestedString(page.Object, "status", "failureMessage")
	return msg
}

func Classify(page *unstructured.Unstructured, reports []*unstructured.Unstructured, owners, clusters map[resourceid.Ref]*unstructured.Unstructured, partial bool) *Classification {
	out := &Classification{ReportsIncomplete: partial}
	subject := objectRef(page)
	reverse := IsManagedCluster(page)
	labels := map[string]*ClusterLabel{}
	requested := map[resourceid.Ref]map[string]string{}
	labelsFor := func(owner *unstructured.Unstructured) map[string]string {
		ref := objectRef(owner)
		if requested[ref] == nil {
			requested[ref] = classifierLabels(owner)
		}
		return requested[ref]
	}
	out.Failure = controllerReason(classifierFailure(page))
	for _, report := range reports {
		source, target := reportSource(report), summaryCluster(report)
		if target.Namespace == "" && target.Name == "" || report.GetDeletionTimestamp() != nil {
			continue
		}
		if reverse && target != subject || !reverse && source != subject {
			continue
		}
		if target.Namespace != report.GetNamespace() || target.Namespace == "" || target.Name == "" || target.Kind == "" {
			out.ReportsIncomplete = true
			continue
		}
		if !reverse {
			row := clusterResult(report, labelsFor(page), clusters[target], owners)
			out.ClustersIncomplete = out.ClustersIncomplete || row.Unchecked
			for _, l := range row.Labels {
				if l.State == "Blocked" && l.Holder == nil {
					out.OwnersIncomplete = true
				}
			}
			out.Clusters = append(out.Clusters, row)
			continue
		}
		owner := owners[source]
		if owner == nil || owner.GetDeletionTimestamp() != nil {
			out.OwnersIncomplete = true
			continue
		}
		for _, l := range reportedLabels(report, labelsFor(owner), page, owners) {
			if l.State == "No longer requested" {
				continue
			}
			row := labels[l.Key]
			if row == nil {
				row = &ClusterLabel{Key: l.Key, Current: l.Current}
				labels[l.Key] = row
				out.Labels = append(out.Labels, row)
			}
			if l.State == "Blocked" {
				row.Requests = append(row.Requests, LabelRequest{source, *l.Requested})
				if row.Owner == nil && l.Holder != nil {
					row.Owner = l.Holder
					if value, ok := labelsFor(owners[*l.Holder])[l.Key]; ok && (l.Current == nil || *l.Current != value) {
						row.Expected = &value
					}
				}
			} else {
				row.Owner = &source
				row.Expected = l.Requested
			}
		}
	}
	slices.SortFunc(out.Labels, func(a, b *ClusterLabel) int {
		if (a.Expected == nil) != (b.Expected == nil) {
			if a.Expected != nil {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(out.Labels) > detailLimit {
		out.OmittedLabels = len(out.Labels) - detailLimit
		out.Labels = out.Labels[:detailLimit]
	}
	remaining := 500
	for _, row := range out.Labels {
		slices.SortFunc(row.Requests, func(a, b LabelRequest) int { return compareClusters(a.Classifier, b.Classifier) })
		if len(row.Requests) > remaining {
			row.OmittedRequests = len(row.Requests) - remaining
			row.Requests = row.Requests[:remaining]
		}
		remaining -= len(row.Requests)
	}
	slices.SortFunc(out.Clusters, func(a, b ClusterResult) int {
		return cmp.Or(cmp.Compare(a.priority(), b.priority()), compareClusters(a.Cluster, b.Cluster))
	})
	if len(out.Clusters) > detailLimit {
		out.OmittedClusters = len(out.Clusters) - detailLimit
		out.Clusters = out.Clusters[:detailLimit]
	}
	remaining = 500
	for i := range out.Clusters {
		row := &out.Clusters[i]
		row.Labels = slices.DeleteFunc(row.Labels, func(l ReportedLabel) bool { return l.State == "Managed" || l.State == "Unchecked" })
		if len(row.Labels) > remaining {
			row.OmittedLabels = len(row.Labels) - remaining
			row.Labels = row.Labels[:remaining]
		}
		remaining -= len(row.Labels)
	}
	return out
}

type ClassifierCounts struct {
	Failed     bool `json:"failed,omitempty"`
	Matched    int  `json:"matched"`
	Problems   int  `json:"problems"`
	Incomplete bool `json:"incomplete,omitempty"`
}

func CountClassifications(pages, reports []*unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured, partial bool) map[string]*ClassifierCounts {
	out := map[string]*ClassifierCounts{}
	requested := map[resourceid.Ref]map[string]string{}
	for _, page := range pages {
		requested[objectRef(page)] = classifierLabels(page)
		out[page.GetName()] = &ClassifierCounts{Incomplete: partial, Failed: classifierFailure(page) != ""}
	}
	type key struct{ source, cluster resourceid.Ref }
	matched, problems := map[key]bool{}, map[key]bool{}
	for _, report := range reports {
		ref, source := summaryCluster(report), reportSource(report)
		count := out[source.Name]
		if count == nil || requested[source] == nil || ref.Namespace == "" && ref.Name == "" || report.GetDeletionTimestamp() != nil {
			continue
		}
		if ref.Namespace == "" || ref.Name == "" || ref.Kind == "" || ref.Namespace != report.GetNamespace() {
			count.Incomplete = true
			continue
		}
		row := clusterResult(report, requested[source], clusters[ref], nil)
		if row.Unchecked {
			count.Incomplete = true
		}
		id := key{source, ref}
		if row.matches && !matched[id] {
			count.Matched++
			matched[id] = true
		}
		if row.problem() && !problems[id] {
			count.Problems++
			problems[id] = true
		}
	}
	return out
}
