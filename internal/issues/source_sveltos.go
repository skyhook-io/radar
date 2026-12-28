package issues

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func sveltosIssue(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) *Issue {
	finding := sveltos.ObjectFinding(u)
	if finding == nil || kind != u.GetKind() || gvr.Group != resourceid.GroupFromAPIVersion(u.GetAPIVersion()) {
		return nil
	}
	severity := SeverityWarning
	if finding.Critical {
		severity = SeverityCritical
	}
	issue := newConditionIssue(gvr, kind, u.GetNamespace(), u.GetName(), severity, finding.Reason, quoteReport(finding.Message), time.Time{}, false, finding.Reason, u.GetCreationTimestamp().Time)
	issue.Cause, issue.Action = finding.Cause, finding.Action
	if kind != "ClusterSummary" {
		return &issue
	}
	for _, owner := range u.GetOwnerReferences() {
		if owner.Name == "" || resourceid.GroupFromAPIVersion(owner.APIVersion) != sveltos.ConfigGroup {
			continue
		}
		switch owner.Kind {
		case "ClusterProfile":
			issue.Owner = Ref{Group: sveltos.ConfigGroup, Kind: owner.Kind, Name: owner.Name}
		case "Profile":
			issue.Owner = Ref{Group: sveltos.ConfigGroup, Kind: owner.Kind, Name: owner.Name, Namespace: issue.Namespace}
		default:
			continue
		}
		enrichIdentity(&issue)
		break
	}
	return &issue
}
