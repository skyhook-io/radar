package facts

import (
	"cmp"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// GitOpsController describes one readable Argo CD Application or Flux
// Kustomization/HelmRelease managing the workload, with sync policy flags when
// the controller object is cached.
type GitOpsController struct {
	Ref    resourceid.Ref
	Tool   string
	Policy gitops.SyncPolicy
}

// GitOpsValue holds the GitOps owning-controller evidence for a workload.
type GitOpsValue struct {
	Evidence    ownership.ManagerState
	Controllers []GitOpsController
	Via         *resourceid.Ref // controller ancestor when management is inherited
}

func readGitOps(
	session ownership.ReadSession,
	relSession relations.Session,
	access ownership.Access,
	target resourceid.Ref,
	fetchedUID types.UID,
) *Fact[GitOpsValue] {
	answer := ownership.NewView(session, access).Manager(target)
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
	if fetchedUID != "" && answer.Subject.Read.Object.UID != fetchedUID {
		return incompleteFact[GitOpsValue](readreason.ReadError)
	}

	evidence := answer.Direct
	var viaRef *resourceid.Ref
	if answer.Via != nil {
		evidence = *answer.Via
		via := answer.Via.Object
		viaRef = &via
	}

	switch answer.State {
	case ownership.ManagerAgree, ownership.ManagerListed, ownership.ManagerShared, ownership.ManagerDisagree:
		recorders := orderedRecorders(evidence.Recorders, answer.Lead)
		if len(recorders) == 0 {
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target.Namespace, answer)
		}
		controllers := make([]GitOpsController, 0, len(recorders))
		for _, ref := range recorders {
			controllers = append(controllers, borrowGitOpsController(relSession, ref))
		}
		return &Fact[GitOpsValue]{
			State: StateKnown,
			Value: &GitOpsValue{Evidence: answer.State, Controllers: controllers, Via: viaRef},
		}

	case ownership.ManagerClaimed:
		claims := activeGitOpsClaims(evidence.Claims)
		if len(claims) == 0 {
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target.Namespace, answer)
		}
		if slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool { return c.Check == ownership.ClaimWithheld }) {
			return incompleteFact[GitOpsValue](readreason.UserForbidden)
		}
		if !slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool { return c.Check != ownership.ClaimMissing }) {
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target.Namespace, answer)
		}
		if answer.Lead != nil && ownership.IsRecordingManager(answer.Lead.GroupKind()) && answer.Lead.Namespace != "" &&
			slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool {
				return c.Check == ownership.ClaimOmitted || c.Check == ownership.ClaimUnreadable
			}) &&
			access.CanRead(answer.Lead.GroupKind(), answer.Lead.Namespace) == ownership.Allowed {
			return &Fact[GitOpsValue]{
				State: StateKnown,
				Value: &GitOpsValue{
					Evidence:    ownership.ManagerClaimed,
					Controllers: []GitOpsController{borrowGitOpsController(relSession, *answer.Lead)},
					Via:         viaRef,
				},
			}
		}
		return incompleteFact[GitOpsValue](primaryReason(collectGitOpsIncompleteReasons(session.Catalog(), access, target.Namespace, answer)))

	case ownership.ManagerUnknown:
		return incompleteFact[GitOpsValue](primaryReason(collectGitOpsIncompleteReasons(session.Catalog(), access, target.Namespace, answer)))

	case ownership.ManagerNone:
		return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target.Namespace, answer)

	default:
		return incompleteFact[GitOpsValue](readreason.ReadError)
	}
}

func orderedRecorders(recorders []resourceid.Ref, lead *resourceid.Ref) []resourceid.Ref {
	out := make([]resourceid.Ref, 0, len(recorders))
	if lead != nil && ownership.IsRecordingManager(lead.GroupKind()) && slices.Contains(recorders, *lead) {
		out = append(out, *lead)
	}
	for _, r := range recorders {
		if ownership.IsRecordingManager(r.GroupKind()) && (lead == nil || r != *lead) {
			out = append(out, r)
		}
	}
	return out
}

func activeGitOpsClaims(claims []ownership.CheckedClaim) []ownership.CheckedClaim {
	var out []ownership.CheckedClaim
	for _, c := range claims {
		if !c.Copied && c.Source != gitops.ClaimHelmRelease && ownership.IsRecordingManager(c.Manager.GroupKind()) {
			out = append(out, c)
		}
	}
	return out
}

func resolveGitOpsAbsentOrIncomplete(catalog *ownership.Catalog, access ownership.Access, targetNS string, answer ownership.ManagerAnswer) *Fact[GitOpsValue] {
	if reasons := collectGitOpsIncompleteReasons(catalog, access, targetNS, answer); len(reasons) > 0 {
		return incompleteFact[GitOpsValue](primaryReason(reasons))
	}
	return &Fact[GitOpsValue]{State: StateKnown}
}

func collectGitOpsIncompleteReasons(catalog *ownership.Catalog, access ownership.Access, targetNS string, answer ownership.ManagerAnswer) []readreason.Code {
	var reasons []readreason.Code
	reasons = appendEvidenceReasons(reasons, answer.Direct)
	if answer.Via != nil {
		reasons = appendEvidenceReasons(reasons, *answer.Via)
	}
	for _, b := range answer.Between {
		reasons = appendEvidenceReasons(reasons, b)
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
		dCluster := access.CanRead(gk, "")
		if dCluster == ownership.Allowed && allNamespaces {
			continue
		}
		if dCluster == ownership.Denied {
			reasons = append(reasons, readreason.UserForbidden)
			continue
		}
		if access.CanRead(gk, targetNS) == ownership.Undecided {
			reasons = append(reasons, readreason.UserPermissionCheckFailed)
		} else {
			reasons = append(reasons, readreason.UserForbidden)
		}
	}
	return reasons
}

func appendEvidenceReasons(reasons []readreason.Code, e ownership.ManagerEvidence) []readreason.Code {
	for _, g := range e.Gaps {
		reasons = append(reasons, cmp.Or(g.Reason, readreason.ReadError))
	}
	if e.Undecided {
		reasons = append(reasons, readreason.UserPermissionCheckFailed)
	}
	if e.Unreadable > 0 || e.Remote > 0 {
		reasons = append(reasons, readreason.ReadError)
	}
	return reasons
}

func borrowGitOpsController(relSession relations.Session, ref resourceid.Ref) GitOpsController {
	ctrl := GitOpsController{Ref: ref, Tool: gitops.ToolFor(ref.Group, ref.Kind)}
	if relSession == nil {
		return ctrl
	}
	if obj, read := relSession.Borrow(ref); read.State == ownership.Present {
		if u, ok := obj.(*unstructured.Unstructured); ok {
			ctrl.Policy, _ = gitops.ControllerSyncPolicy(ref.Group, ref.Kind, u)
		}
	}
	return ctrl
}
