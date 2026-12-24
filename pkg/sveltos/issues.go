package sveltos

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	// clusterNotReadyGrace suppresses brief SveltosCluster startup flaps when
	// status.ready is false without a Down connection or failureMessage.
	clusterNotReadyGrace = 60 * time.Second
	// driftDetectedGrace gives Sveltos a reconcile window to self-heal detected
	// drift before raising SveltosDriftDetected.
	driftDetectedGrace = 5 * time.Minute
)

// ObjectFinding is one live operational issue derived from a single Sveltos
// object without cross-object joins.
type ObjectFinding struct {
	Reason              string
	Message             string
	Fingerprint         string
	Target              Ref
	TargetFailure       string
	ConflictOwner       Ref `json:"-"`
	Retrying            bool
	ConsecutiveFailures int64
}

// IsIssueKind reports whether (group, kind) is handled by Sveltos issue
// detection instead of generic CRD condition walking.
func IsIssueKind(group, kind string) bool {
	return (group == ConfigGroup && (kind == "ClusterSummary" || kind == "ClusterProfile" || kind == "Profile")) ||
		(group == ClusterGroup && kind == "SveltosCluster")
}

// SummarySyncMode returns the syncMode recorded on a ClusterSummary's embedded
// clusterProfileSpec snapshot.
func SummarySyncMode(summary *unstructured.Unstructured) string {
	if summary == nil {
		return ""
	}
	return nestedString(summary.Object, "spec", "clusterProfileSpec", "syncMode")
}

// SummaryOwner returns the owning ClusterProfile or Profile reference recorded
// in a ClusterSummary's ownerReferences. A namespaced Profile lives in the
// ClusterSummary's own namespace.
func SummaryOwner(summary *unstructured.Unstructured) (kind, namespace, name, uid string, ok bool) {
	if summary == nil {
		return "", "", "", "", false
	}
	for _, owner := range summary.GetOwnerReferences() {
		if resourceid.GroupFromAPIVersion(owner.APIVersion) != ConfigGroup {
			continue
		}
		switch owner.Kind {
		case "ClusterProfile":
			return "ClusterProfile", "", owner.Name, string(owner.UID), owner.Name != ""
		case "Profile":
			return "Profile", summary.GetNamespace(), owner.Name, string(owner.UID), owner.Name != ""
		}
	}
	return "", "", "", "", false
}

// EvaluateObjectIssuesRedacted derives single-object operational findings for
// SveltosCluster, ClusterSummary, ClusterProfile, and Profile objects and runs
// redact over free-text diagnostic fields before clipping.
func EvaluateObjectIssuesRedacted(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	if u == nil {
		return nil
	}
	group := resourceid.GroupFromAPIVersion(u.GetAPIVersion())
	kind := u.GetKind()
	switch {
	case group == ClusterGroup && kind == "SveltosCluster":
		return evaluateClusterIssues(u, now, redact)
	case group == ConfigGroup && kind == "ClusterSummary":
		return evaluateSummaryIssues(u, now, redact)
	case group == ConfigGroup && (kind == "ClusterProfile" || kind == "Profile"):
		return evaluateProfileIssues(u, redact)
	default:
		return nil
	}
}

func evaluateClusterIssues(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	c := describeCluster(u, redact)
	switch {
	case c.ConnectionStatus == "Down":
		message := fmt.Sprintf("Sveltos can't reach cluster %s/%s, so it can't deliver or update profiles there.", u.GetNamespace(), u.GetName())
		if c.Reason != "" {
			message += " " + c.Reason
		}
		return []ObjectFinding{{Reason: "SveltosConnectionDown", Message: message}}
	case c.Reason != "":
		return []ObjectFinding{{
			Reason:  "SveltosClusterFailure",
			Message: fmt.Sprintf("Sveltos cluster %s/%s: %s", u.GetNamespace(), u.GetName(), c.Reason),
		}}
	case c.Ready != nil && !*c.Ready:
		created := u.GetCreationTimestamp().Time
		if !created.IsZero() && now.Sub(created) < clusterNotReadyGrace {
			return nil
		}
		return []ObjectFinding{{
			Reason:  "SveltosClusterNotReady",
			Message: fmt.Sprintf("Sveltos cluster %s/%s is not ready.", u.GetNamespace(), u.GetName()),
		}}
	default:
		return nil
	}
}

var missingReferencePattern = regexp.MustCompile(`Referenced resource: \S+ \S+ does not exist`)

// IsMissingReference reports Sveltos' message for a referenced object that does
// not exist on the management cluster. Sveltos records it as non-retriable but
// reconciles again when the object is created.
func IsMissingReference(message string) bool {
	return missingReferencePattern.MatchString(message)
}

// BlocksDeletion reports Sveltos' message for a half-set tenant ServiceAccount
// label pair, which also stops the cleanup of a deleted ClusterSummary.
func BlocksDeletion(message string) bool {
	return strings.Contains(message, "Nothing is deployed or removed until fixed")
}

func evaluateSummaryIssues(u *unstructured.Unstructured, now time.Time, redact func(string) string) []ObjectFinding {
	var out []ObjectFinding
	subject := "Sveltos delivery"
	if target, ok := SummaryTarget(u); ok {
		subject = strings.TrimPrefix(target.Namespace+"/"+target.Name, "/")
	}

	summaryFailure := clipDiagnostic(redact, withoutConflictOwner(nestedString(u.Object, "status", "failureMessage")), maxDiagnosticBytes)
	if summaryFailure != "" {
		out = append(out, ObjectFinding{
			Reason:  "SveltosSummaryFailure",
			Message: subject + ": " + summaryFailure,
		})
	}

	specCopy := nestedMap(u.Object, "spec", "clusterProfileSpec")
	dryRun := nestedString(specCopy, "syncMode") == "DryRun"
	effective, featureDetails := evaluateFeatures(specCopy, u, dryRun, redact)
	helmDetails, conflicts := evaluateHelmReleases(u, effective, dryRun, redact)

	helmFeatureEmitted := false
	for _, ef := range effective {
		if !ef.Failing {
			continue
		}
		id := ef.FeatureID
		if id == "" {
			id = "Feature"
		}
		if id == "Helm" && helmConflictExplainsFailure(ef.FailureMessage, conflicts) {
			continue
		}
		reason := "SveltosFeatureFailed"
		detail := cmp.Or(withoutHelmConflictOwners(ef.FailureMessage, conflicts), ef.FailureReason, id+" delivery failed")
		var conflictOwner Ref
		if resourceConflictPattern.MatchString(detail) {
			conflictOwner = resourceConflictOwner(detail, u.GetNamespace())
			reason = "SveltosResourceConflict"
			detail = withoutConflictOwner(detail)
		}
		message := subject + ": " + clipDiagnostic(redact, detail, maxDiagnosticBytes)
		if ef.NonRetriable && reason == "SveltosFeatureFailed" && !IsMissingReference(detail) {
			message += " Sveltos will not retry this failure."
		}
		if id == "Helm" {
			helmFeatureEmitted = true
		}
		out = append(out, ObjectFinding{
			Reason:              reason,
			Message:             message,
			Fingerprint:         id,
			ConflictOwner:       conflictOwner,
			Retrying:            ef.Retrying,
			ConsecutiveFailures: ef.ConsecutiveFailures,
		})
	}

	for _, fd := range featureDetails {
		if fd.Drift == nil || fd.Drift.Reconciled {
			continue
		}
		detectedAt, ok := parseTimestamp(fd.Drift.LastDetected)
		if !ok || now.IsZero() || now.Sub(detectedAt) < driftDetectedGrace {
			continue
		}
		id := fd.FeatureID
		if id == "" {
			id = "Feature"
		}
		msg := fmt.Sprintf("%s: %s drift detected at %s has not been reconciled.", subject, id, fd.Drift.LastDetected)
		if len(fd.Drift.Latest) > 0 {
			names := make([]string, 0, min(3, len(fd.Drift.Latest)))
			for i, ref := range fd.Drift.Latest {
				if i >= 3 {
					break
				}
				if ref.Namespace != "" {
					names = append(names, fmt.Sprintf("%s %s/%s", ref.Kind, ref.Namespace, ref.Name))
				} else {
					names = append(names, fmt.Sprintf("%s %s", ref.Kind, ref.Name))
				}
			}
			msg += " Drifted: " + strings.Join(names, ", ")
			if len(fd.Drift.Latest) > 3 || fd.Drift.Truncated {
				msg += " and more"
			}
			msg += "."
		}
		out = append(out, ObjectFinding{
			Reason:      "SveltosDriftDetected",
			Message:     clipDiagnostic(redact, msg, maxDiagnosticBytes),
			Fingerprint: "drift/" + id,
		})
	}

	for _, rel := range helmDetails {
		display := helmReleaseRef(rel.ReleaseNamespace, rel.ReleaseName)
		if rel.RawStatus == "Conflict" {
			reason := "SveltosHelmConflict"
			message := fmt.Sprintf("%s: another profile manages Helm release %s, so this one can't.", subject, display)
			if dryRun {
				reason = "SveltosHelmWouldConflict"
				message = fmt.Sprintf("%s: Helm release %s would conflict with another profile if applied.", subject, display)
			}
			out = append(out, ObjectFinding{
				Reason:      reason,
				Message:     message,
				Fingerprint: rel.ReleaseNamespace + "/" + rel.ReleaseName,
			})
		}
		if rel.FailureMessage != "" && !(helmFeatureEmitted && rel.RepeatsFeatureFailure) {
			out = append(out, ObjectFinding{
				Reason:      "SveltosReleaseFailed",
				Message:     fmt.Sprintf("%s: Helm release %s failed. %s", subject, display, rel.FailureMessage),
				Fingerprint: "release/" + display,
			})
		}
	}
	return out
}

func HelmConflictSummary(claimant *unstructured.Unstructured, releaseKey string, summaries []*unstructured.Unstructured) *unstructured.Unstructured {
	for _, release := range readRawHelmReleases(claimant) {
		if release.releaseNamespace+"/"+release.releaseName == releaseKey {
			if owner := helmConflictSummary(claimant, release, summaries); owner != nil {
				return owner
			}
		}
	}
	return nil
}

func evaluateProfileIssues(u *unstructured.Unstructured, redact func(string) string) []ObjectFinding {
	d, _ := readDeliveryIndexed(u, nil, nil, ScopeRead{}, nil, nil, nil, ScopeRead{}, ScopeRead{}, redact)
	profileLabel := "ClusterProfile " + u.GetName()
	if u.GetKind() == "Profile" {
		profileLabel = "Profile " + u.GetNamespace() + "/" + u.GetName()
	}
	var out []ObjectFinding
	for _, td := range d.Targets {
		if td.Detail.ProfileFailure == "" {
			continue
		}
		ref := td.Detail.Ref
		targetLabel := ref.Name
		if ref.Namespace != "" {
			targetLabel = ref.Namespace + "/" + ref.Name
		}
		out = append(out, ObjectFinding{
			Reason:        "SveltosProfileFailedTarget",
			Message:       fmt.Sprintf("%s failed to reconcile target %s: %s", profileLabel, targetLabel, td.Detail.ProfileFailure),
			Fingerprint:   fmt.Sprintf("%s/%s/%s", ref.Group, ref.Kind, targetLabel),
			Target:        ref,
			TargetFailure: td.Detail.ProfileFailure,
		})
	}
	return out
}

func helmReleaseRef(namespace, name string) string {
	if strings.TrimSpace(namespace) == "" {
		return name
	}
	return namespace + "/" + name
}
