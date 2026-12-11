package k8score

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const sveltosConfigGroup = "config.projectsveltos.io"

// Messages Radar puts in place of a withheld Sveltos dry-run diff.
const (
	SveltosSecretDiffWithheld = "Radar withheld this diff: it holds the contents of a Secret."
	SveltosValuesDiffWithheld = "Radar withheld this values diff: rendered Helm values can include data read from Secrets."
)

// sveltosReportEntryLists are the ClusterReport status arrays whose entries
// name a Kubernetes resource and carry Sveltos' verdict in message.
var sveltosReportEntryLists = []string{"resourceReports", "kustomizeResourceReports", "helmResourceReports"}

// RedactSveltosClusterReport withholds the dry-run diffs in a Sveltos
// ClusterReport that can disclose Secret data. For an Update, Sveltos writes a
// unified diff of the whole deployed and proposed object into message, so a
// Secret's old and new values appear there base64-encoded; a Helm "Update
// Values" diff holds the rendered values, which valuesFrom and template
// references can fill from Secrets the reader cannot get. Both readable
// through a ClusterReport would let anyone with access to the report read
// Secrets on every managed cluster. Every read path applies this: the informer
// transform for cached objects and StripUnstructuredFields for direct reads.
// openreports.io also has a ClusterReport, so the group is matched exactly.
func RedactSveltosClusterReport(obj map[string]any) {
	if obj["kind"] != "ClusterReport" {
		return
	}
	apiVersion, _ := obj["apiVersion"].(string)
	if !strings.HasPrefix(apiVersion, sveltosConfigGroup+"/") {
		return
	}
	status, _ := obj["status"].(map[string]any)
	if status == nil {
		return
	}
	for _, list := range sveltosReportEntryLists {
		entries, _ := status[list].([]any)
		for _, entry := range entries {
			e, _ := entry.(map[string]any)
			resource, _ := e["resource"].(map[string]any)
			if e == nil || resource == nil || resource["kind"] != "Secret" || !isCoreGroup(resource["group"]) {
				continue
			}
			if message, _ := e["message"].(string); isUnifiedDiff(message) {
				e["message"] = SveltosSecretDiffWithheld
			}
		}
	}
	releases, _ := status["releaseReports"].([]any)
	for _, entry := range releases {
		e, _ := entry.(map[string]any)
		if message, _ := e["message"].(string); e != nil && isUnifiedDiff(message) {
			e["message"] = SveltosValuesDiffWithheld
		}
	}
}

func isCoreGroup(group any) bool {
	g, ok := group.(string)
	return group == nil || (ok && g == "")
}

// isUnifiedDiff matches the diffs Sveltos writes (gotextdiff.ToUnified), which
// always open with a "--- " header line. Conflict and status messages don't.
func isUnifiedDiff(message string) bool {
	return strings.HasPrefix(strings.TrimLeft(message, " \t\r\n"), "--- ")
}

// RedactSveltosUnstructured redacts Secret and Helm-values dry-run diffs on a
// Sveltos ClusterReport in place. Callers holding shared objects must
// deep-copy before calling it.
func RedactSveltosUnstructured(u *unstructured.Unstructured) {
	if u != nil {
		RedactSveltosClusterReport(u.Object)
	}
}
