package issues

import (
	"strings"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/subject"
)

// resourceKey is the canonical group|kind|namespace|name key, shared with
// pkg/resourceid so issue grouping and audit deep-links never drift apart.
func resourceKey(group, kind, namespace, name string) string {
	return resourceid.ResourceKey(group, kind, namespace, name)
}

// enrichIdentity derives the grouping subject, scope, and deterministic ID for a
// classified issue via the shared pkg/subject resolver. The subject is the
// topmost owner when one was resolved (member pods collapse under their
// workload), otherwise the resource itself — issues' owner is pre-resolved by
// the detectors, so this is a depth-0 use of the shared Subject identity. Must
// run after classifyIssue (the category is part of the ID). subject.StableID is
// byte-identical to the previous local hash, so no existing issue re-keys.
func enrichIdentity(i *Issue) {
	subjRef := Ref{Group: i.Group, Kind: i.Kind, Namespace: i.Namespace, Name: i.Name}
	if i.Owner.Kind != "" {
		subjRef = i.Owner
	}
	scope := subject.ScopeForKind(subjRef.Kind)
	// ScopeForKind reads the Kind alone; Longhorn's longhorn.io Node is not a node.
	if subjRef.Kind == "Node" && subjRef.Group != "" {
		scope = subject.ScopeUnknown
	}
	i.GroupingScope = issuesapi.Scope(scope)
	i.ID = subject.StableID(scope, identityKey(subjRef), discriminator(i))
}

// RebindIdentity regenerates subject-derived fields after a caller replaces an
// owner to enforce its visibility boundary.
func RebindIdentity(i *Issue) {
	enrichIdentity(i)
}

// discriminator is the cause portion of the issue ID. Category alone is the
// user-facing rollup but too coarse to be the durable identity for categories
// where one subject can have several distinct causes: it would collapse them
// into one row and drop every cause but the representative's. So:
//   - a detector-supplied stable Fingerprint (missing-ref target) splits each
//     distinct cause into its own issue;
//   - unknown has no curated grouping, so key on source+reason;
//   - every other (single-cause) category stays category-only — byte-identical
//     to the prior ID, so those issues do not re-key.
func discriminator(i *Issue) string {
	switch {
	case i.Fingerprint != "":
		return string(i.Category) + "\x00" + i.Fingerprint
	case i.Category == issuesapi.CategoryUnknown:
		return string(i.Category) + "\x00" + string(i.Source) + "\x00" + i.Reason
	default:
		return string(i.Category)
	}
}

// identityKey is the grouping key an issue ID is built from: the subject's
// resourceKey, except for a Job whose name ends in a generated segment
// (velero's ...-maintain-job-<unix-ms>, trivy's node-collector-<hash>). Those
// are runs of one series, so they share a key built from the name without that
// segment. The "JobSeries" kind token keeps it apart from a real Job named like
// the series. The issue still names a real Job: only the ID changes.
func identityKey(r Ref) string {
	if r.Kind == "Job" {
		if series, ok := JobSeriesName(r.Name); ok {
			return resourceKey(r.Group, "JobSeries", r.Namespace, series)
		}
	}
	return resourceKey(r.Group, r.Kind, r.Namespace, r.Name)
}

// JobSeriesName strips one generated last segment from a Job name.
func JobSeriesName(name string) (string, bool) {
	idx := strings.LastIndex(name, "-")
	if idx <= 0 || !generatedSegment(name[idx+1:]) {
		return "", false
	}
	return name[:idx], true
}

// k8sRandAlphabet is the alphabet of Kubernetes generated name suffixes
// (k8s.io/apimachinery/pkg/util/rand), which has no vowels.
const k8sRandAlphabet = "bcdfghjklmnpqrstvwxz2456789"

// generatedSegment reports whether a name segment looks machine-generated:
// exactly 5 characters of the Kubernetes random alphabet (a generateName
// suffix, which may have no digit), 8+ digits (timestamps, CronJob run
// numbers, dates), or 5+ characters of the random alphabet with a digit
// (hashes encoded with it, like trivy's). A hex ID (a1b2c3d4) is not
// generated: it may name a tenant or a commit, not a run.
func generatedSegment(s string) bool {
	isRand := strings.Trim(s, k8sRandAlphabet) == ""
	if len(s) == 5 && isRand {
		return true
	}
	if !strings.ContainsAny(s, "0123456789") {
		return false
	}
	isDigits := strings.Trim(s, "0123456789") == ""
	return len(s) >= 8 && isDigits || len(s) >= 5 && isRand
}
