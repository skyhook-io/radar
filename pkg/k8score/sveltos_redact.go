package k8score

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const sveltosConfigGroup = "config.projectsveltos.io"

// SveltosWithheldReason identifies why Radar withheld a dry-run diff or message.
type SveltosWithheldReason string

const (
	SveltosWithheldSecretObject        SveltosWithheldReason = "secret_object"
	SveltosWithheldHelmValues          SveltosWithheldReason = "helm_values"
	SveltosWithheldSecretSourceProfile SveltosWithheldReason = "secret_source_profile"
	SveltosWithheldOwnerUnresolved     SveltosWithheldReason = "owner_unresolved"
)

// Messages Radar puts in place of a withheld Sveltos dry-run diff or message.
const (
	SveltosSecretDiffWithheld   = "Radar withheld this diff: it holds the contents of a Secret."
	SveltosValuesDiffWithheld   = "Radar withheld this values diff: rendered Helm values can include data read from Secrets."
	SveltosSecretSourceWithheld = "Radar withheld this diff: this profile deploys content read from a Secret, and you can't read its ClusterReports."
)

// SveltosWithheldReasonForMessage maps Radar's redacted placeholder messages
// back to their typed withholding reason.
func SveltosWithheldReasonForMessage(message string) SveltosWithheldReason {
	switch message {
	case SveltosSecretDiffWithheld:
		return SveltosWithheldSecretObject
	case SveltosValuesDiffWithheld:
		return SveltosWithheldHelmValues
	case SveltosSecretSourceWithheld:
		return SveltosWithheldSecretSourceProfile
	default:
		return ""
	}
}

// sveltosReportEntryLists are the ClusterReport status arrays whose entries
// name a Kubernetes resource and carry Sveltos' verdict in message.
var sveltosReportEntryLists = []string{"resourceReports", "kustomizeResourceReports", "helmResourceReports"}

// IsSveltosClusterReport reports whether u is a config.projectsveltos.io ClusterReport.
func IsSveltosClusterReport(u *unstructured.Unstructured) bool {
	if u == nil {
		return false
	}
	return isSveltosClusterReportMap(u.Object)
}

func isSveltosClusterReportMap(obj map[string]any) bool {
	if obj == nil || obj["kind"] != "ClusterReport" {
		return false
	}
	apiVersion, _ := obj["apiVersion"].(string)
	return strings.HasPrefix(apiVersion, sveltosConfigGroup+"/")
}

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
	if !isSveltosClusterReportMap(obj) {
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

// RedactSveltosClusterReportWith withholds Secret and Helm-values unified diffs
// and passes every remaining report message through redact (when non-nil) so
// credentials echoed in diffs or apply errors are scrubbed even for callers
// with direct clusterreports access.
func RedactSveltosClusterReportWith(obj map[string]any, redact func(string) string) {
	if !isSveltosClusterReportMap(obj) {
		return
	}
	RedactSveltosClusterReport(obj)
	if redact == nil {
		return
	}
	status, _ := obj["status"].(map[string]any)
	if status == nil {
		return
	}
	redactEntryMessage := func(e map[string]any) {
		if e == nil {
			return
		}
		message, ok := e["message"].(string)
		if !ok || message == "" || message == SveltosSecretDiffWithheld || message == SveltosValuesDiffWithheld || message == SveltosSecretSourceWithheld {
			return
		}
		e["message"] = redact(message)
	}
	for _, list := range sveltosReportEntryLists {
		entries, _ := status[list].([]any)
		for _, entry := range entries {
			e, _ := entry.(map[string]any)
			redactEntryMessage(e)
		}
	}
	releases, _ := status["releaseReports"].([]any)
	for _, entry := range releases {
		e, _ := entry.(map[string]any)
		redactEntryMessage(e)
	}
}

// RedactSveltosClusterReportSecretSource withholds Secret and Helm-values
// unified diffs and replaces every remaining non-empty report message (diffs
// and Sveltos status/error messages alike) with SveltosSecretSourceWithheld.
func RedactSveltosClusterReportSecretSource(obj map[string]any) {
	if !isSveltosClusterReportMap(obj) {
		return
	}
	RedactSveltosClusterReport(obj)
	status, _ := obj["status"].(map[string]any)
	if status == nil {
		return
	}
	withholdEntryMessage := func(e map[string]any) {
		if e == nil {
			return
		}
		message, ok := e["message"].(string)
		if !ok || message == "" || message == SveltosSecretDiffWithheld || message == SveltosValuesDiffWithheld {
			return
		}
		e["message"] = SveltosSecretSourceWithheld
	}
	for _, list := range sveltosReportEntryLists {
		entries, _ := status[list].([]any)
		for _, entry := range entries {
			e, _ := entry.(map[string]any)
			withholdEntryMessage(e)
		}
	}
	releases, _ := status["releaseReports"].([]any)
	for _, entry := range releases {
		e, _ := entry.(map[string]any)
		withholdEntryMessage(e)
	}
}

// ProjectSveltosClusterReportStructure strips all free-form diffs and messages
// from a Sveltos ClusterReport in place, retaining only entry structure
// (action + resource identity or Helm release identity/version) for callers
// authorized through ClusterSummaries without direct clusterreports access.
func ProjectSveltosClusterReportStructure(obj map[string]any) {
	if !isSveltosClusterReportMap(obj) {
		return
	}
	status, _ := obj["status"].(map[string]any)
	if status == nil {
		return
	}
	projected := make(map[string]any)
	for _, list := range sveltosReportEntryLists {
		entries, ok := status[list].([]any)
		if !ok {
			continue
		}
		out := make([]any, 0, len(entries))
		for _, entry := range entries {
			e, ok := entry.(map[string]any)
			if !ok || e == nil {
				continue
			}
			pe := make(map[string]any, 2)
			if action, ok := e["action"]; ok {
				pe["action"] = action
			}
			if res, ok := e["resource"].(map[string]any); ok && res != nil {
				pr := make(map[string]any, 4)
				for _, field := range []string{"group", "kind", "namespace", "name"} {
					if v, exists := res[field]; exists {
						pr[field] = v
					}
				}
				pe["resource"] = pr
			}
			out = append(out, pe)
		}
		projected[list] = out
	}
	if releases, ok := status["releaseReports"].([]any); ok {
		out := make([]any, 0, len(releases))
		for _, entry := range releases {
			e, ok := entry.(map[string]any)
			if !ok || e == nil {
				continue
			}
			pe := make(map[string]any, 5)
			for _, field := range []string{"action", "releaseName", "releaseNamespace", "chartName", "chartVersion"} {
				if v, exists := e[field]; exists {
					pe[field] = v
				}
			}
			out = append(out, pe)
		}
		projected["releaseReports"] = out
	}
	obj["status"] = projected
}

// RedactSveltosReportCopy returns a deep copy of a Sveltos ClusterReport with
// Secret/Helm-values diffs withheld and remaining messages passed through redact.
// Non-ClusterReport objects are returned unchanged.
func RedactSveltosReportCopy(u *unstructured.Unstructured, redact func(string) string) *unstructured.Unstructured {
	if !IsSveltosClusterReport(u) {
		return u
	}
	cp := u.DeepCopy()
	RedactSveltosClusterReportWith(cp.Object, redact)
	return cp
}

// RedactSveltosReportSecretSourceCopy returns a deep copy of a Sveltos
// ClusterReport with Secret/Helm-values diffs withheld and all remaining
// non-empty diffs and Sveltos messages replaced by SveltosSecretSourceWithheld.
// Non-ClusterReport objects are returned unchanged.
func RedactSveltosReportSecretSourceCopy(u *unstructured.Unstructured) *unstructured.Unstructured {
	if !IsSveltosClusterReport(u) {
		return u
	}
	cp := u.DeepCopy()
	RedactSveltosClusterReportSecretSource(cp.Object)
	return cp
}

// ProjectSveltosReportStructureCopy returns a deep copy of a Sveltos
// ClusterReport stripped to entry structure only. Non-ClusterReport objects
// are returned unchanged.
func ProjectSveltosReportStructureCopy(u *unstructured.Unstructured) *unstructured.Unstructured {
	if !IsSveltosClusterReport(u) {
		return u
	}
	cp := u.DeepCopy()
	ProjectSveltosClusterReportStructure(cp.Object)
	return cp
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
