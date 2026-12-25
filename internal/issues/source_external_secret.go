package issues

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/externalsecrets"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const reasonExternalSecretRefreshOverdue = "ExternalSecretRefreshOverdue"

func externalSecretRefreshIssue(u *unstructured.Unstructured, now time.Time) (Issue, bool) {
	ready, _ := conditions.Find(u, "Ready")
	if ready.Status != "True" || ready.Reason != "SecretSynced" || u.GetDeletionTimestamp() != nil || isTransientCRDCondition(u, ready.Reason) {
		return Issue{}, false
	}
	// ESO records generation-metadataHash. The current interval might have
	// been shortened since the last successful reconciliation.
	gen, hash, _ := strings.Cut(nestedString(u.Object, "status", "syncedResourceVersion"), "-")
	if u.GetGeneration() <= 0 || gen != strconv.FormatInt(u.GetGeneration(), 10) || hash == "" {
		return Issue{}, false
	}
	spec, ok := u.Object["spec"].(map[string]any)
	if !ok || spec["syncWindows"] != nil {
		return Issue{}, false
	}
	creation, _, err := unstructured.NestedString(spec, "target", "creationPolicy")
	if err != nil {
		return Issue{}, false
	}
	switch creation {
	case "", "Owner", "Orphan", "Merge", "CreateOrMerge":
	default:
		return Issue{}, false
	}
	r := externalsecrets.ReadRefresh(spec)
	if !r.Periodic() || r.Immutable || !r.Valid || r.Interval <= 0 {
		return Issue{}, false
	}
	last, err := time.Parse(time.RFC3339, nestedString(u.Object, "status", "refreshTime"))
	created := u.GetCreationTimestamp().Time
	if err != nil || last.IsZero() || last.Before(created) {
		return Issue{}, false
	}
	// A slow reconcile and clock skew matter most at short intervals.
	// Add separately so even the longest valid duration cannot overflow.
	threshold := last.Add(r.Interval).Add(max(r.Interval, 5*time.Minute))
	if !now.After(threshold) {
		return Issue{}, false
	}
	interval := r.Interval.String()
	if r.Interval%time.Minute == 0 {
		interval = strings.TrimSuffix(interval, "0s")
		if r.Interval%time.Hour == 0 {
			interval = strings.TrimSuffix(interval, "0m")
		}
	}
	msg := fmt.Sprintf("Last recorded sync at %s. Expected every %s. The operator still reports Ready=True.", last.UTC().Format(time.RFC3339), interval)
	issue := Issue{
		Group: "external-secrets.io", Kind: "ExternalSecret", Namespace: u.GetNamespace(), Name: u.GetName(),
		Severity: SeverityWarning, Source: SourceCondition, Reason: reasonExternalSecretRefreshOverdue,
		Message: msg, MessageSource: issuesapi.MessageSourceRadar, Cause: msg,
		Action:            "Check whether External Secrets Operator is running and reconciling this namespace. Rotated values may not have reached the Secret.",
		ResourceCreatedAt: created, FirstSeen: threshold, LastSeen: now, Count: 1,
	}
	classifyIssue(&issue)
	enrichIdentity(&issue)
	return issue, true
}
