package facts

import (
	"cmp"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// GitOpsController describes one readable Argo CD Application or Flux
// Kustomization/HelmRelease/ResourceSet whose local status or inventory records the
// workload (or its controller ancestor), with controller-wide sync policy
// flags when the controller object is cached.
type GitOpsController struct {
	Ref    resourceid.Ref
	Policy gitops.SyncPolicy
}

// GitOpsValue holds verified GitOps controller evidence that the caller can
// read for a workload. A non-empty Controllers slice is positive evidence, not
// a claim of sole or complete inventory.
type GitOpsValue struct {
	Controllers []GitOpsController
	Via         *resourceid.Ref // controller ancestor when management is inherited
}

func readGitOps(
	session ownership.ReadSession,
	relSession relations.Session,
	access ownership.Access,
	target resourceid.Ref,
	fetched *ownership.Observation,
) *Fact[GitOpsValue] {
	view := ownership.NewView(session, access)
	if fetched != nil {
		view.Seed(*fetched)
	}
	answer := view.Manager(target)
	if reason := accessDenyReason(answer.Subject.Access); reason != "" {
		return incompleteFact[GitOpsValue](reason)
	}
	if !answer.Subject.Present() {
		switch answer.Subject.Read.State {
		case ownership.Unavailable:
			return incompleteFact[GitOpsValue](answer.Subject.Read.Gap.Reason)
		case ownership.Absent:
			return incompleteFact[GitOpsValue](readreason.ObjectNotFound)
		default:
			return incompleteFact[GitOpsValue](readreason.ReadError)
		}
	}
	if fetched != nil && fetched.UID != "" && answer.Subject.Read.Object.UID != fetched.UID {
		return incompleteFact[GitOpsValue](readreason.ReadError)
	}

	evidence := answer.Direct
	var viaRef *resourceid.Ref
	if answer.Via != nil {
		evidence = *answer.Via
		via := answer.Via.Object
		viaRef = &via
	}

	// Only controllers whose local status or inventory records the workload (or
	// its controller ancestor) qualify as confirmed managers.
	if len(evidence.Recorders) > 0 {
		// view.Manager already memoized RecordingManagers(evidence.Object); reuse
		// those observations to match the recorded controller by UID without extra reads.
		if recorders := orderedRecorders(view.RecordingManagers(evidence.Object).Managers, answer.Lead); len(recorders) > 0 {
			controllers := make([]GitOpsController, 0, len(recorders))
			for _, rec := range recorders {
				controllers = append(controllers, borrowGitOpsController(relSession, rec))
			}
			return &Fact[GitOpsValue]{
				State: StateKnown,
				Value: &GitOpsValue{Controllers: controllers, Via: viaRef},
			}
		}
	}

	if reasons := collectGitOpsIncompleteReasons(session.Catalog(), access, answer); len(reasons) > 0 {
		return incompleteFact[GitOpsValue](primaryReason(reasons))
	}
	return &Fact[GitOpsValue]{State: StateKnown}
}

func orderedRecorders(recorders []ownership.Observation, lead *resourceid.Ref) []ownership.Observation {
	out := make([]ownership.Observation, 0, len(recorders))
	if lead != nil && ownership.IsRecordingManager(lead.GroupKind()) {
		if i := slices.IndexFunc(recorders, func(r ownership.Observation) bool { return r.Ref == *lead }); i >= 0 {
			out = append(out, recorders[i])
		}
	}
	for _, r := range recorders {
		if ownership.IsRecordingManager(r.Ref.GroupKind()) && (lead == nil || r.Ref != *lead) {
			out = append(out, r)
		}
	}
	return out
}

func collectGitOpsIncompleteReasons(catalog *ownership.Catalog, access ownership.Access, answer ownership.ManagerAnswer) []readreason.Code {
	var reasons []readreason.Code
	reasons = appendEvidenceReasons(reasons, access, answer.Direct)
	if answer.Via != nil {
		reasons = appendEvidenceReasons(reasons, access, *answer.Via)
	}
	for _, b := range answer.Between {
		reasons = appendEvidenceReasons(reasons, access, b)
	}
	switch answer.ChainEnd {
	case ownership.ChainEndUnfollowed:
		switch {
		case answer.Stop == nil:
			reasons = append(reasons, readreason.ReadError)
		case answer.Stop.Owner.State == ownership.OwnerGone || answer.Stop.Owner.State == ownership.OwnerReplaced || answer.Stop.Owner.State == ownership.OwnerExcluded:
		case answer.Stop.Owner.State == ownership.OwnerWithheld:
			reasons = append(reasons, readreason.UserForbidden)
		case answer.Stop.Owner.State == ownership.OwnerUnknown:
			reasons = append(reasons, cmp.Or(answer.Stop.Owner.Gap.Reason, readreason.ReadError))
		default:
			reasons = append(reasons, readreason.ReadError)
		}
	case ownership.ChainEndCycle, ownership.ChainEndTruncated:
		reasons = append(reasons, readreason.ReadError)
	}

	// Never report absent unless the caller can read every served GitOps kind across all namespaces.
	_, allNamespaces := access.Namespaces()
	for _, gk := range ownership.RecordingManagerKinds() {
		served, reason := kindServed(catalog, gk)
		if !served {
			if reason != "" {
				reasons = append(reasons, reason)
			}
			continue
		}
		switch dCluster := access.CanRead(gk, ""); {
		case dCluster == ownership.Allowed && allNamespaces:
			continue
		case dCluster == ownership.Undecided:
			reasons = append(reasons, readreason.UserPermissionCheckFailed)
		default:
			reasons = append(reasons, readreason.UserForbidden)
		}
	}
	return reasons
}

func appendEvidenceReasons(reasons []readreason.Code, access ownership.Access, e ownership.ManagerEvidence) []readreason.Code {
	for _, g := range e.Gaps {
		reasons = append(reasons, cmp.Or(g.Reason, readreason.ReadError))
	}
	if e.Undecided {
		reasons = append(reasons, readreason.UserPermissionCheckFailed)
	}
	if e.Unreadable > 0 || e.Remote > 0 {
		reasons = append(reasons, readreason.ReadError)
	}
	for _, c := range e.Claims {
		if c.Copied || c.Source == gitops.ClaimHelmRelease || !ownership.IsRecordingManager(c.Manager.GroupKind()) {
			continue
		}
		if reason := claimIncompleteReason(access, c); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	return reasons
}

func claimIncompleteReason(access ownership.Access, c ownership.CheckedClaim) readreason.Code {
	switch c.Check {
	case ownership.ClaimMissing:
		return ""
	case ownership.ClaimWithheld:
		return readreason.UserForbidden
	case ownership.ClaimUnchecked:
		if c.Manager.Namespace != "" {
			if r := accessDenyReason(access.CanRead(c.Manager.GroupKind(), c.Manager.Namespace)); r != "" {
				return r
			}
		}
		return readreason.ReadError
	default:
		// ClaimOmitted, ClaimUnreadable, ClaimRemote, ClaimUnresolved: metadata
		// claims without confirmed local status/inventory never become known managers
		// or known absence.
		return readreason.ReadError
	}
}

func borrowGitOpsController(relSession relations.Session, recorder ownership.Observation) GitOpsController {
	ctrl := GitOpsController{Ref: recorder.Ref}
	if relSession == nil {
		return ctrl
	}
	if obj, read := relSession.Borrow(recorder.Ref); read.State == ownership.Present {
		if u, ok := obj.(*unstructured.Unstructured); ok && recorder.UID != "" && u.GetUID() == recorder.UID {
			ctrl.Policy, _ = gitops.ControllerSyncPolicy(recorder.Ref.Group, recorder.Ref.Kind, u)
		}
	}
	return ctrl
}
