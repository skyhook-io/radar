package facts

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// GitOpsController describes one readable Argo CD Application or Flux
// Kustomization/HelmRelease managing the workload, with sync policy fields
// populated where known from the cached controller object.
type GitOpsController struct {
	Tool      string `json:"tool"`
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	AutoSync  *bool  `json:"autoSync,omitempty"`
	SelfHeal  *bool  `json:"selfHeal,omitempty"`
	Prune     *bool  `json:"prune,omitempty"`
	Suspended *bool  `json:"suspended,omitempty"`
}

// GitOpsValue holds the GitOps owning-controller evidence for a workload.
type GitOpsValue struct {
	Evidence    ownership.ManagerState `json:"evidence"`
	Controllers []GitOpsController     `json:"controllers"`
	// Via, when non-nil, names the controller ancestor through which GitOps
	// management was inherited (for example, an operator CR owning the workload).
	Via *resourceid.Ref `json:"via,omitempty"`
}

// GitOpsFact is the outcome of the GitOps owning-controller lookup:
//   - State == StateKnown && Value != nil: one or more readable GitOps
//     controllers manage the workload (with selfHeal/prune where known).
//   - State == StateKnown && Value == nil: all served GitOps controller kinds
//     were checked across all namespaces with caller authorization and complete
//     inventories, and none managed the workload.
//   - State == StateIncomplete: the lookup could not be completed (Reason
//     carries the primary pkg/readreason code).
type GitOpsFact struct {
	State  State
	Value  *GitOpsValue
	Reason readreason.Code
}

// Present reports whether a known GitOps controller manages the workload.
func (f *GitOpsFact) Present() bool {
	return f != nil && f.State == StateKnown && f.Value != nil && len(f.Value.Controllers) > 0
}

// Absent reports whether the lookup proved no served GitOps controller manages the workload.
func (f *GitOpsFact) Absent() bool {
	return f != nil && f.State == StateKnown && (f.Value == nil || len(f.Value.Controllers) == 0)
}

func incompleteGitOps(reason readreason.Code) *GitOpsFact {
	if reason == "" {
		reason = readreason.ReadError
	}
	return &GitOpsFact{State: StateIncomplete, Reason: reason}
}

func readGitOps(
	session ownership.ReadSession,
	relSession relations.Session,
	hasRelSession bool,
	access ownership.Access,
	target resourceid.Ref,
	fetched ownership.Observation,
	hasFetched bool,
) *GitOpsFact {
	view := ownership.NewView(session, access)
	answer := view.Manager(target)

	switch answer.Subject.Access {
	case ownership.Allowed:
	case ownership.Undecided:
		return incompleteGitOps(readreason.UserPermissionCheckFailed)
	default:
		return incompleteGitOps(readreason.UserForbidden)
	}
	if !answer.Subject.Present() {
		switch answer.Subject.Read.State {
		case ownership.Unavailable:
			return incompleteGitOps(answer.Subject.Read.Gap.Reason)
		case ownership.Absent:
			return incompleteGitOps(readreason.ObjectNotFound)
		default:
			return incompleteGitOps(readreason.ReadError)
		}
	}
	if hasFetched && fetched.UID != "" && answer.Subject.Read.Object.UID != fetched.UID {
		return incompleteGitOps(readreason.ReadError)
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
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target, answer)
		}
		controllers := make([]GitOpsController, 0, len(recorders))
		for _, ref := range recorders {
			controllers = append(controllers, borrowGitOpsController(relSession, hasRelSession, ref))
		}
		return &GitOpsFact{
			State: StateKnown,
			Value: &GitOpsValue{
				Evidence:    answer.State,
				Controllers: controllers,
				Via:         viaRef,
			},
		}

	case ownership.ManagerClaimed:
		claims := activeGitOpsClaims(evidence.Claims)
		if len(claims) == 0 {
			// Native Helm release annotations alone do not represent a GitOps
			// owning controller; verify GitOps inventory completeness before
			// reporting absent.
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target, answer)
		}
		if slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool { return c.Check == ownership.ClaimWithheld }) {
			return incompleteGitOps(readreason.UserForbidden)
		}
		allMissing := !slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool { return c.Check != ownership.ClaimMissing })
		if allMissing {
			return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target, answer)
		}
		if answer.Lead != nil && ownership.IsRecordingManager(answer.Lead.GroupKind()) && answer.Lead.Namespace != "" {
			hasReadableExisting := slices.ContainsFunc(claims, func(c ownership.CheckedClaim) bool {
				return c.Check == ownership.ClaimOmitted || c.Check == ownership.ClaimUnreadable
			})
			if hasReadableExisting && access.CanRead(answer.Lead.GroupKind(), answer.Lead.Namespace) == ownership.Allowed {
				ctrl := borrowGitOpsController(relSession, hasRelSession, *answer.Lead)
				return &GitOpsFact{
					State: StateKnown,
					Value: &GitOpsValue{
						Evidence:    ownership.ManagerClaimed,
						Controllers: []GitOpsController{ctrl},
						Via:         viaRef,
					},
				}
			}
		}
		reasons := collectGitOpsIncompleteReasons(session.Catalog(), access, target, answer)
		return incompleteGitOps(primaryReason(reasons))

	case ownership.ManagerUnknown:
		reasons := collectGitOpsIncompleteReasons(session.Catalog(), access, target, answer)
		return incompleteGitOps(primaryReason(reasons))

	case ownership.ManagerNone:
		return resolveGitOpsAbsentOrIncomplete(session.Catalog(), access, target, answer)

	default:
		return incompleteGitOps(readreason.ReadError)
	}
}

func orderedRecorders(recorders []resourceid.Ref, lead *resourceid.Ref) []resourceid.Ref {
	out := make([]resourceid.Ref, 0, len(recorders))
	if lead != nil && ownership.IsRecordingManager(lead.GroupKind()) && slices.Contains(recorders, *lead) {
		out = append(out, *lead)
	}
	for _, r := range recorders {
		if !ownership.IsRecordingManager(r.GroupKind()) {
			continue
		}
		if lead != nil && r == *lead {
			continue
		}
		out = append(out, r)
	}
	return out
}

func activeGitOpsClaims(claims []ownership.CheckedClaim) []ownership.CheckedClaim {
	var out []ownership.CheckedClaim
	for _, c := range claims {
		if c.Copied || c.Source == gitops.ClaimHelmRelease {
			continue
		}
		if !ownership.IsRecordingManager(c.Manager.GroupKind()) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func resolveGitOpsAbsentOrIncomplete(catalog *ownership.Catalog, access ownership.Access, target resourceid.Ref, answer ownership.ManagerAnswer) *GitOpsFact {
	reasons := collectGitOpsIncompleteReasons(catalog, access, target, answer)
	if len(reasons) > 0 {
		return incompleteGitOps(primaryReason(reasons))
	}
	return &GitOpsFact{State: StateKnown}
}

func collectGitOpsIncompleteReasons(catalog *ownership.Catalog, access ownership.Access, target resourceid.Ref, answer ownership.ManagerAnswer) []readreason.Code {
	var reasons []readreason.Code
	reasons = appendEvidenceReasons(reasons, answer.Direct)
	if answer.Via != nil {
		reasons = appendEvidenceReasons(reasons, *answer.Via)
	}
	for _, b := range answer.Between {
		reasons = appendEvidenceReasons(reasons, b)
	}
	reasons = appendChainReasons(reasons, answer)
	reasons = appendGitOpsKindsAccessReasons(reasons, catalog, access, target.Namespace)
	return reasons
}

func appendEvidenceReasons(reasons []readreason.Code, e ownership.ManagerEvidence) []readreason.Code {
	for _, g := range e.Gaps {
		if g.Reason != "" {
			reasons = append(reasons, g.Reason)
		} else {
			reasons = append(reasons, readreason.ReadError)
		}
	}
	if e.Undecided {
		reasons = append(reasons, readreason.UserPermissionCheckFailed)
	}
	if e.Unreadable > 0 || e.Remote > 0 {
		reasons = append(reasons, readreason.ReadError)
	}
	return reasons
}

func appendChainReasons(reasons []readreason.Code, answer ownership.ManagerAnswer) []readreason.Code {
	switch answer.ChainEnd {
	case ownership.ChainEndUnfollowed:
		if answer.Stop == nil {
			return append(reasons, readreason.ReadError)
		}
		switch answer.Stop.Owner.State {
		case ownership.OwnerGone, ownership.OwnerReplaced, ownership.OwnerExcluded:
			return reasons
		case ownership.OwnerWithheld:
			return append(reasons, readreason.UserForbidden)
		case ownership.OwnerUnknown:
			if answer.Stop.Owner.Gap.Reason != "" {
				return append(reasons, answer.Stop.Owner.Gap.Reason)
			}
			return append(reasons, readreason.ReadError)
		default:
			return append(reasons, readreason.ReadError)
		}
	case ownership.ChainEndCycle, ownership.ChainEndTruncated:
		return append(reasons, readreason.ReadError)
	}
	return reasons
}

// appendGitOpsKindsAccessReasons ensures an absence claim is never emitted
// unless the caller can read every served GitOps controller kind across all
// namespaces (since Argo CD and Flux objects commonly live outside the target's
// namespace).
func appendGitOpsKindsAccessReasons(reasons []readreason.Code, catalog *ownership.Catalog, access ownership.Access, targetNamespace string) []readreason.Code {
	_, allNamespaces := access.Namespaces()
	for _, gk := range ownership.RecordingManagerKinds() {
		if catalog.Ambiguous(gk) {
			reasons = append(reasons, readreason.ReadError)
			continue
		}
		if _, served := catalog.Kind(gk); !served {
			if !catalog.CoversGroup(gk.Group) {
				reasons = append(reasons, readreason.ReadError)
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
		// dCluster is Undecided (or Allowed while Namespaces() is restricted):
		// probe the target namespace to separate a failed permission check from
		// a caller who simply lacks cluster-wide GitOps read access.
		if access.CanRead(gk, targetNamespace) == ownership.Undecided {
			reasons = append(reasons, readreason.UserPermissionCheckFailed)
		} else {
			reasons = append(reasons, readreason.UserForbidden)
		}
	}
	return reasons
}

func borrowGitOpsController(relSession relations.Session, hasRelSession bool, ref resourceid.Ref) GitOpsController {
	ctrl := GitOpsController{
		Tool:      gitops.ToolFor(ref.Group, ref.Kind),
		Group:     ref.Group,
		Kind:      ref.Kind,
		Namespace: ref.Namespace,
		Name:      ref.Name,
	}
	if !hasRelSession {
		return ctrl
	}
	obj, read := relSession.Borrow(ref)
	if read.State != ownership.Present {
		return ctrl
	}
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return ctrl
	}

	switch ref.GroupKind() {
	case ownership.ArgoApplication:
		automated, _, _ := unstructured.NestedMap(u.Object, "spec", "syncPolicy", "automated")
		auto := gitops.ArgoAutoSyncEnabled(u)
		selfHealRaw, _ := automated["selfHeal"].(bool)
		pruneRaw, _ := automated["prune"].(bool)
		ctrl.AutoSync = boolPtr(auto)
		ctrl.SelfHeal = boolPtr(auto && selfHealRaw)
		ctrl.Prune = boolPtr(auto && pruneRaw)

	case ownership.FluxKustomization:
		suspended, _, _ := unstructured.NestedBool(u.Object, "spec", "suspend")
		pruneVal, _, _ := unstructured.NestedBool(u.Object, "spec", "prune")
		ctrl.AutoSync = boolPtr(!suspended)
		ctrl.SelfHeal = boolPtr(!suspended)
		ctrl.Prune = boolPtr(pruneVal)
		ctrl.Suspended = boolPtr(suspended)

	case ownership.FluxHelmRelease:
		suspended, _, _ := unstructured.NestedBool(u.Object, "spec", "suspend")
		mode, _, _ := unstructured.NestedString(u.Object, "spec", "driftDetection", "mode")
		ctrl.AutoSync = boolPtr(!suspended)
		ctrl.SelfHeal = boolPtr(!suspended && mode == "enabled")
		ctrl.Suspended = boolPtr(suspended)
	}
	return ctrl
}
