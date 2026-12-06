package issues

import (
	"time"

	"github.com/skyhook-io/radar/pkg/sveltos"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func isSveltosIssueKind(group, kind string) bool {
	return sveltos.IsIssueKind(group, kind)
}

func detectSveltosIssues(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured) []Issue {
	return detectSveltosIssuesAt(gvr, kind, u, time.Now())
}

func detectSveltosIssuesAt(gvr schema.GroupVersionResource, kind string, u *unstructured.Unstructured, now time.Time) []Issue {
	if u == nil || !sveltos.IsIssueKind(gvr.Group, kind) {
		return nil
	}
	findings := sveltos.EvaluateObjectIssues(u, now)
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
