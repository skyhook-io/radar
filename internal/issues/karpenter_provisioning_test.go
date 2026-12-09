package issues

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

func TestCompose_KarpenterPoolProvisioningGroupingAndRBACDegradation(t *testing.T) {
	now := time.Now().UTC()
	det := k8s.Detection{
		Kind:             "Pod",
		Namespace:        "ml",
		Name:             "train-abc12",
		OwnerGroup:       "apps",
		OwnerKind:        "Deployment",
		OwnerName:        "train",
		Severity:         "high",
		Reason:           "Unschedulable",
		Message:          `Waiting for Karpenter NodePool "gpu-batch-ready" to provision — recent launches failed (VcpuLimitExceeded ×4) (0/12 nodes available)`,
		RawMessage:       "0/12 nodes are available: 12 node(s) didn't match Pod's node affinity/selector.",
		Cause:            `Pod is waiting for Karpenter NodePool "gpu-batch-ready" to provision capacity, but recent launches failed (VcpuLimitExceeded ×4).`,
		Action:           `Inspect NodePool "gpu-batch-ready" in Capacity Activity and resolve the cloud launch failure (quota, instance capacity, or NodeClass/pool constraints); keep the pod's placement unless you intend to move it to another pool.`,
		OnsetAt:          now.Add(-5 * time.Minute),
		CapacityRelevant: true,
		KarpenterPoolProvisioning: &k8s.KarpenterPoolProvisioning{
			Pools: []string{"gpu-batch-ready"},
			LaunchFailures: []capacitymodel.PoolLaunchFailureSummary{{
				PoolName:       "gpu-batch-ready",
				TotalFailures:  4,
				LaunchFailures: 4,
				Reasons:        []capacitymodel.PoolFailureReasonCount{{Reason: "VcpuLimitExceeded", Count: 4}},
				LatestReason:   "VcpuLimitExceeded",
				LatestMessage:  "VcpuLimitExceeded: You have requested more vCPU capacity than your current vCPU limit of 0 allows",
			}},
			HasClaimFailure: true,
		},
		SchedulingBlocker:                     &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-batch-ready"},
		SchedulingPodUID:                      "pod-uid-1",
		SuppressSchedulingBlockerWhenVerified: true,
		RequiredReads: []issuesapi.EvidenceRead{
			{Group: karpenter.Group, Resource: "nodepools", Verb: "list"},
			{Group: karpenter.Group, Resource: "nodeclaims", Verb: "list"},
		},
		Degraded: &issuesapi.DegradedFinding{
			Message:          "no node has karpenter.sh/nodepool=gpu-batch-ready (0/12 nodes available)",
			Action:           "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			KeepSubjectOnset: true,
			ClearRawMessage:  true,
		},
	}
	det2 := det
	det2.Name = "train-def34"

	provider := &fakeProvider{scheduling: []k8s.Detection{det, det2}}

	t.Run("authorized caller keeps grouped Karpenter diagnosis and DiagnosticContext", func(t *testing.T) {
		got := Compose(provider, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1 grouped Deployment issue: %+v", len(got), got)
		}
		iss := got[0]
		if iss.Kind != "Deployment" || iss.Name != "train" {
			t.Fatalf("subject = %s/%s, want Deployment/train", iss.Kind, iss.Name)
		}
		if !strings.Contains(iss.Cause, "VcpuLimitExceeded ×4") {
			t.Errorf("Cause = %q, want VcpuLimitExceeded ×4", iss.Cause)
		}
		if strings.Contains(strings.ToLower(iss.Action), "relax") {
			t.Errorf("Action must not say relax: %q", iss.Action)
		}
		if iss.DiagnosticContext == nil {
			t.Fatal("expected DiagnosticContext with karpenter_pool_provisioning fact")
		}
		foundFact := false
		for _, f := range iss.DiagnosticContext.Facts {
			if f.Type == factKarpenterPoolProvisioning && len(f.Refs) == 1 && f.Refs[0].Kind == karpenter.NodePoolKind && f.Refs[0].Name == "gpu-batch-ready" {
				foundFact = true
			}
		}
		if !foundFact {
			t.Fatalf("expected karpenter_pool_provisioning fact referencing NodePool/gpu-batch-ready, got %+v", iss.DiagnosticContext.Facts)
		}
		if iss.SchedulingBlocker != nil {
			t.Errorf("authorized caller must have missing_node_selector SchedulingBlocker suppressed, got %+v", iss.SchedulingBlocker)
		}
	})

	t.Run("caller denied NodePools degrades to byte-for-byte identical JSON as absent-pool baseline (no raw_message or blocker oracle)", func(t *testing.T) {
		got := Compose(provider, Filters{
			Grouped: true,
			CanReadEvidence: func(read EvidenceRead) bool {
				return read.Group != karpenter.Group
			},
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1", len(got))
		}
		iss := got[0]
		if iss.RawMessage != "" {
			t.Errorf("denied caller leaked RawMessage = %q, want empty", iss.RawMessage)
		}
		if strings.Contains(iss.Message, "VcpuLimitExceeded") || strings.Contains(iss.Cause, "VcpuLimitExceeded") {
			t.Errorf("denied caller leaked launch failure: msg=%q cause=%q", iss.Message, iss.Cause)
		}
		if iss.DiagnosticContext != nil {
			for _, f := range iss.DiagnosticContext.Facts {
				if f.Type == factKarpenterPoolProvisioning {
					t.Errorf("denied caller retained karpenter_pool_provisioning fact: %+v", f)
				}
			}
		}
		if iss.OnsetUnknown {
			t.Errorf("KeepSubjectOnset should preserve pod condition onset on degradation")
		}
		if iss.SchedulingBlocker == nil || iss.SchedulingBlocker.Value != "gpu-batch-ready" {
			t.Errorf("denied caller must keep SchedulingBlocker so hidden pool is indistinguishable from missing pool, got %+v", iss.SchedulingBlocker)
		}

		// Compare serialized wire response against the absent-pool baseline.
		absentDet := k8s.Detection{
			Kind:              "Pod",
			Namespace:         "ml",
			Name:              "train-abc12",
			OwnerGroup:        "apps",
			OwnerKind:         "Deployment",
			OwnerName:         "train",
			Severity:          "high",
			Reason:            "Unschedulable",
			Message:           "no node has karpenter.sh/nodepool=gpu-batch-ready (0/12 nodes available)",
			Action:            "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt:           now.Add(-5 * time.Minute),
			CapacityRelevant:  true,
			SchedulingBlocker: &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-batch-ready"},
			SchedulingPodUID:  "pod-uid-1",
		}
		absentDet2 := absentDet
		absentDet2.Name = "train-def34"
		absentGot := Compose(&fakeProvider{scheduling: []k8s.Detection{absentDet, absentDet2}}, Filters{
			Grouped:         true,
			CanReadEvidence: func(read EvidenceRead) bool { return read.Group != karpenter.Group },
		})
		if len(absentGot) != 1 {
			t.Fatalf("absent issues = %d, want 1", len(absentGot))
		}
		// Normalize wall-clock LastSeen before comparing exact JSON bytes.
		iss.LastSeen = now
		absentGot[0].LastSeen = now
		deniedJSON, err := json.Marshal(iss)
		if err != nil {
			t.Fatalf("marshal denied: %v", err)
		}
		absentJSON, err := json.Marshal(absentGot[0])
		if err != nil {
			t.Fatalf("marshal absent: %v", err)
		}
		if string(deniedJSON) != string(absentJSON) {
			t.Errorf("denied JSON differs from absent-pool JSON (RBAC oracle):\ndenied: %s\nabsent: %s", deniedJSON, absentJSON)
		}
	})

	t.Run("mixed rolling-update pods neutralize workload headline and strip karpenter_pool_provisioning fact", func(t *testing.T) {
		badSibling := k8s.Detection{
			Kind:       "Pod",
			Namespace:  "ml",
			Name:       "train-new99",
			OwnerGroup: "apps",
			OwnerKind:  "Deployment",
			OwnerName:  "train",
			Severity:   "high",
			Reason:     "Unschedulable",
			Message:    "no node has custom=typo (0/12 nodes available)",
			Action:     "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt:    now.Add(-1 * time.Minute),
		}
		mixedProvider := &fakeProvider{scheduling: []k8s.Detection{det, badSibling}}
		got := Compose(mixedProvider, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1 grouped Deployment issue", len(got))
		}
		if got[0].DiagnosticContext != nil {
			for _, f := range got[0].DiagnosticContext.Facts {
				if f.Type == factKarpenterPoolProvisioning {
					t.Fatalf("mixed group must not carry sibling's karpenter_pool_provisioning fact: %+v", f)
				}
			}
		}
		if strings.Contains(got[0].Message, "Waiting for Karpenter") {
			t.Errorf("mixed group headline must not claim waiting for Karpenter: %q", got[0].Message)
		}
		if !strings.Contains(got[0].Message, "mixed scheduling blockers") {
			t.Errorf("mixed group headline = %q, want neutral mixed scheduling blockers headline", got[0].Message)
		}
		if got[0].RawMessage != "" {
			t.Errorf("mixed group RawMessage = %q, want empty", got[0].RawMessage)
		}
	})
}

func TestCompose_KarpenterPinnedPoolGroupingAndRBACDegradation(t *testing.T) {
	now := time.Now().UTC()
	notReadyDet := k8s.Detection{
		Kind:             "Pod",
		Namespace:        "ml",
		Name:             "train-abc12",
		OwnerGroup:       "apps",
		OwnerKind:        "Deployment",
		OwnerName:        "train",
		Severity:         "high",
		Reason:           "Unschedulable",
		Message:          `Targeted Karpenter NodePool "gpu-broken" is NotReady (ec2nodeclasses.karpenter.k8s.aws "gpu" is forbidden: User "system:serviceaccount:karpenter:karpenter" cannot get resource) (0/12 nodes available)`,
		RawMessage:       "0/12 nodes are available: 12 node(s) didn't match Pod's node affinity/selector.",
		Cause:            `Pod targets Karpenter NodePool "gpu-broken", which exists but is NotReady (NodeClassNotReady), so Karpenter cannot provision nodes for it.`,
		Action:           `Inspect NodePool "gpu-broken" and its referenced NodeClass to resolve why the pool is NotReady; keep the pod's placement unless you intend to move it to another pool.`,
		OnsetAt:          now.Add(-5 * time.Minute),
		CapacityRelevant: true,
		KarpenterPinnedPool: &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolNotReady,
			Pools: []capacitymodel.PinnedNodePoolBlocker{{
				PoolName:    "gpu-broken",
				ReadyReason: "NodeClassNotReady",
			}},
		},
		SchedulingBlocker:                     &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
		SchedulingPodUID:                      "pod-uid-1",
		SuppressSchedulingBlockerWhenVerified: true,
		RequiredReads:                         []issuesapi.EvidenceRead{{Group: karpenter.Group, Resource: "nodepools", Verb: "list"}},
		Degraded: &issuesapi.DegradedFinding{
			Message:          "no node has karpenter.sh/nodepool=gpu-broken (0/12 nodes available)",
			Action:           "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			KeepSubjectOnset: true,
			ClearRawMessage:  true,
		},
	}

	t.Run("authorized caller keeps Unschedulable identity even when condition contains forbidden text, attaches karpenter_pinned_pool, and suppresses SchedulingBlocker", func(t *testing.T) {
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{notReadyDet}}, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1", len(got))
		}
		iss := got[0]
		if iss.Reason != "Unschedulable" || iss.Category != issuesapi.CategoryUnschedulable {
			t.Fatalf("reason/category = %q/%q, want Unschedulable/%q", iss.Reason, iss.Category, issuesapi.CategoryUnschedulable)
		}
		if iss.SchedulingBlocker != nil {
			t.Errorf("authorized caller must suppress SchedulingBlocker, got %+v", iss.SchedulingBlocker)
		}
		if iss.DiagnosticContext == nil || len(iss.DiagnosticContext.Facts) == 0 || iss.DiagnosticContext.Facts[0].Type != factKarpenterPinnedPool {
			t.Fatalf("expected karpenter_pinned_pool fact, got %+v", iss.DiagnosticContext)
		}
		redacted := RedactIssueRelatedRefs(iss, func(ref Ref) bool { return ref.Kind != karpenter.NodePoolKind })
		if redacted.DiagnosticContext != nil {
			for _, f := range redacted.DiagnosticContext.Facts {
				if f.Type == factKarpenterPinnedPool {
					t.Errorf("RedactIssueRelatedRefs must strip karpenter_pinned_pool when NodePool unreadable: %+v", f)
				}
			}
		}
	})

	t.Run("denied caller degrades byte-for-byte identically to absent-pool baseline and survives repeated ForEvidence projection", func(t *testing.T) {
		denyNodePools := func(read EvidenceRead) bool { return read.Group != karpenter.Group }
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{notReadyDet}}, Filters{
			Grouped:         true,
			CanReadEvidence: denyNodePools,
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1", len(got))
		}
		iss := got[0]
		if iss.SchedulingBlocker == nil || iss.SchedulingBlocker.Value != "gpu-broken" {
			t.Fatalf("denied caller must keep SchedulingBlocker, got %+v", iss.SchedulingBlocker)
		}
		// Repeated projection (as in RelatedIssuesFrom) must NOT erase SchedulingBlocker.
		reprojected, ok := ForEvidence(iss, denyNodePools, false)
		if !ok || reprojected.SchedulingBlocker == nil || reprojected.SchedulingBlocker.Value != "gpu-broken" {
			t.Fatalf("reprojected degraded issue lost SchedulingBlocker: ok=%v blocker=%+v", ok, reprojected.SchedulingBlocker)
		}

		absentDet := k8s.Detection{
			Kind:              "Pod",
			Namespace:         "ml",
			Name:              "train-abc12",
			OwnerGroup:        "apps",
			OwnerKind:         "Deployment",
			OwnerName:         "train",
			Severity:          "high",
			Reason:            "Unschedulable",
			Message:           "no node has karpenter.sh/nodepool=gpu-broken (0/12 nodes available)",
			Action:            "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt:           now.Add(-5 * time.Minute),
			CapacityRelevant:  true,
			SchedulingBlocker: &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
			SchedulingPodUID:  "pod-uid-1",
		}
		absentGot := Compose(&fakeProvider{scheduling: []k8s.Detection{absentDet}}, Filters{
			Grouped:         true,
			CanReadEvidence: denyNodePools,
		})
		if len(absentGot) != 1 {
			t.Fatalf("absent issues = %d, want 1", len(absentGot))
		}
		iss.LastSeen = now
		absentGot[0].LastSeen = now
		deniedJSON, _ := json.Marshal(iss)
		absentJSON, _ := json.Marshal(absentGot[0])
		if string(deniedJSON) != string(absentJSON) {
			t.Errorf("denied JSON differs from absent-pool JSON:\ndenied: %s\nabsent: %s", deniedJSON, absentJSON)
		}
	})

	t.Run("mixed rolling-update pods neutralize headline regardless of representative ordering and never withhold for denied caller", func(t *testing.T) {
		taintDet := notReadyDet
		taintDet.Name = "train-zzz99"
		taintDet.Message = `Pod targets Karpenter NodePool "gpu-ready" but does not tolerate taint nvidia.com/gpu=true:NoSchedule (0/12 nodes available)`
		taintDet.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint,
			Pools: []capacitymodel.PinnedNodePoolBlocker{{
				PoolName:          "gpu-ready",
				UntoleratedTaints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			}},
		}
		// Name "train-aaa00" sorts BEFORE "train-zzz99" so the generic pod wins betterRepresentative!
		genericSibling := k8s.Detection{
			Kind:       "Pod",
			Namespace:  "ml",
			Name:       "train-aaa00",
			OwnerGroup: "apps",
			OwnerKind:  "Deployment",
			OwnerName:  "train",
			Severity:   "high",
			Reason:     "Unschedulable",
			Message:    "no node has custom=typo (0/12 nodes available)",
			Action:     "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt:    now.Add(-5 * time.Minute),
		}

		// Precomposed unfiltered flat -> GroupIssues -> per-user ForEvidence (denied nodepools).
		flat := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, Filters{
			Grouped:                 false,
			AllowUnfilteredEvidence: true,
		})
		grouped := GroupIssues(flat)
		if len(grouped) != 1 {
			t.Fatalf("grouped = %d, want 1", len(grouped))
		}
		if !strings.Contains(grouped[0].Message, "mixed scheduling blockers") {
			t.Errorf("grouped headline = %q, want mixed scheduling blockers", grouped[0].Message)
		}
		if grouped[0].DiagnosticContext != nil {
			for _, f := range grouped[0].DiagnosticContext.Facts {
				if f.Type == factKarpenterPinnedPool {
					t.Errorf("mixed group retained karpenter_pinned_pool: %+v", f)
				}
			}
		}
		// Precomposed unfiltered memo -> RelatedIssuesFrom with denied NodePools must
		// refold from degraded flat members to match the absent-pool baseline byte-for-byte
		// (zero "mixed scheduling blockers" side channel on workload OR pod queries).
		denyNodePools := func(read EvidenceRead) bool { return read.Group != karpenter.Group }
		denyOpts := RelatedIssueOptions{
			CanReadEvidence: denyNodePools,
			CanReadRelated:  func(Ref) bool { return true },
		}
		memoDeniedDep := RelatedIssuesFrom(flat, grouped, denyOpts, "apps", "Deployment", "ml", "train")
		if len(memoDeniedDep) != 1 || strings.Contains(memoDeniedDep[0].Message, "mixed scheduling blockers") {
			t.Fatalf("memoized RelatedIssuesFrom(Deployment, denied) leaked mixed headline: %+v", memoDeniedDep)
		}
		memoDeniedPod := RelatedIssuesFrom(flat, grouped, denyOpts, "", "Pod", "ml", "train-zzz99")
		if len(memoDeniedPod) != 1 || strings.Contains(memoDeniedPod[0].Message, "mixed scheduling blockers") || strings.Contains(memoDeniedPod[0].Message, "nvidia.com/gpu") {
			t.Fatalf("memoized RelatedIssuesFrom(Pod, denied) leaked pool or mixed headline: %+v", memoDeniedPod)
		}

		// On the standard Compose path (which authorizes flat members BEFORE GroupIssues),
		// a caller denied NodePools sees exact byte-for-byte parity with the absent-pool baseline.
		deniedGrouped := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, Filters{
			Grouped:         true,
			CanReadEvidence: denyNodePools,
		})
		absentSibling := k8s.Detection{
			Kind:              "Pod",
			Namespace:         "ml",
			Name:              "train-zzz99",
			OwnerGroup:        "apps",
			OwnerKind:         "Deployment",
			OwnerName:         "train",
			Severity:          "high",
			Reason:            "Unschedulable",
			Message:           "no node has karpenter.sh/nodepool=gpu-broken (0/12 nodes available)",
			Action:            "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt:           now.Add(-5 * time.Minute),
			CapacityRelevant:  true,
			SchedulingBlocker: &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
			SchedulingPodUID:  "pod-uid-1",
		}
		absentGrouped := Compose(&fakeProvider{scheduling: []k8s.Detection{absentSibling, genericSibling}}, Filters{
			Grouped:         true,
			CanReadEvidence: denyNodePools,
		})
		if len(deniedGrouped) != 1 || len(absentGrouped) != 1 {
			t.Fatalf("deniedGrouped=%d absentGrouped=%d, want 1 each", len(deniedGrouped), len(absentGrouped))
		}
		deniedGrouped[0].LastSeen = now
		absentGrouped[0].LastSeen = now
		dBytes, _ := json.Marshal(deniedGrouped[0])
		aBytes, _ := json.Marshal(absentGrouped[0])
		if string(dBytes) != string(aBytes) {
			t.Errorf("Compose mixed-group denied JSON differs from absent-pool baseline:\ndenied: %s\nabsent: %s", dBytes, aBytes)
		}

		// Also verify memoized RelatedIssuesFrom matches absent-pool RelatedIssuesFrom byte-for-byte.
		absentFlat := Compose(&fakeProvider{scheduling: []k8s.Detection{absentSibling, genericSibling}}, Filters{
			Grouped:                 false,
			AllowUnfilteredEvidence: true,
		})
		absentMemoDep := RelatedIssuesFrom(absentFlat, GroupIssues(absentFlat), denyOpts, "apps", "Deployment", "ml", "train")
		if len(absentMemoDep) != 1 {
			t.Fatalf("absentMemoDep = %d, want 1", len(absentMemoDep))
		}
		memoDeniedDep[0].LastSeen = now
		absentMemoDep[0].LastSeen = now
		mBytes, _ := json.Marshal(memoDeniedDep[0])
		amBytes, _ := json.Marshal(absentMemoDep[0])
		if string(mBytes) != string(amBytes) {
			t.Errorf("memoized RelatedIssuesFrom denied JSON differs from absent-pool baseline:\nmemo:   %s\nabsent: %s", mBytes, amBytes)
		}

		// Caller with list nodepools (passes CanReadEvidence) but without get nodepools
		// (fails CanReadRelated -> fact stripped before GroupIssues) must STILL get a
		// neutralized mixed headline rather than inheriting one sibling's pinned-pool headline.
		listOnlyGrouped := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
			CanReadRelated:  func(ref Ref) bool { return ref.Kind != karpenter.NodePoolKind },
		})
		if len(listOnlyGrouped) != 1 || !strings.Contains(listOnlyGrouped[0].Message, "mixed scheduling blockers") {
			t.Errorf("list-without-get mixed group = %+v, want neutralized mixed scheduling blockers headline", listOnlyGrouped)
		}

		// Drilling into an individual Pod from a mixed scheduling group via RelatedIssues
		// returns that Pod's own authorized diagnosis while the owning Deployment keeps the
		// neutral mixed headline.
		allowAll := RelatedIssueOptions{
			CanReadEvidence: func(EvidenceRead) bool { return true },
			CanReadRelated:  func(Ref) bool { return true },
		}
		depRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, allowAll, "apps", "Deployment", "ml", "train")
		if len(depRelated) != 1 || !strings.Contains(depRelated[0].Message, "mixed scheduling blockers") {
			t.Fatalf("Deployment RelatedIssues = %+v, want neutral mixed headline", depRelated)
		}
		pinnedPodRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, allowAll, "", "Pod", "ml", "train-zzz99")
		if len(pinnedPodRelated) != 1 || !strings.Contains(pinnedPodRelated[0].Message, "nvidia.com/gpu=true:NoSchedule") {
			t.Fatalf("pinned Pod RelatedIssues = %+v, want pod's own untolerated-taint diagnosis", pinnedPodRelated)
		}
		if pinnedPodRelated[0].DiagnosticContext == nil || len(pinnedPodRelated[0].DiagnosticContext.Facts) == 0 || pinnedPodRelated[0].DiagnosticContext.Facts[0].Type != factKarpenterPinnedPool {
			t.Errorf("pinned Pod RelatedIssues missing karpenter_pinned_pool fact: %+v", pinnedPodRelated[0].DiagnosticContext)
		}
		genericPodRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, allowAll, "", "Pod", "ml", "train-aaa00")
		if len(genericPodRelated) != 1 || !strings.Contains(genericPodRelated[0].Message, "custom=typo") {
			t.Fatalf("generic sibling Pod RelatedIssues = %+v, want pod's own selector mismatch diagnosis", genericPodRelated)
		}
		deniedPodRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, RelatedIssueOptions{
			CanReadEvidence: denyNodePools,
			CanReadRelated:  func(Ref) bool { return true },
		}, "", "Pod", "ml", "train-zzz99")
		if len(deniedPodRelated) != 1 || strings.Contains(deniedPodRelated[0].Message, "nvidia.com/gpu") || strings.Contains(deniedPodRelated[0].Message, "Karpenter") {
			t.Fatalf("denied Pod RelatedIssues leaked NodePool info: %+v", deniedPodRelated)
		}
	})

	t.Run("identical sibling pods with differing scheduler node counts stay grouped without false mixed headline", func(t *testing.T) {
		pod1 := notReadyDet
		pod1.Name = "train-a"
		pod1.Message = `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/12 nodes available)`
		pod2 := notReadyDet
		pod2.Name = "train-b"
		pod2.Message = `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/13 nodes available)`

		got := Compose(&fakeProvider{scheduling: []k8s.Detection{pod1, pod2}}, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(got) != 1 {
			t.Fatalf("issues = %d, want 1", len(got))
		}
		if strings.Contains(got[0].Message, "mixed scheduling blockers") {
			t.Fatalf("node count drift falsely neutralized identical siblings: %q", got[0].Message)
		}
		if !strings.Contains(got[0].Message, `NodePool "gpu-broken" is NotReady`) {
			t.Errorf("grouped headline = %q, want NotReady headline", got[0].Message)
		}
		if got[0].DiagnosticContext == nil || len(got[0].DiagnosticContext.Facts) == 0 || got[0].DiagnosticContext.Facts[0].Type != factKarpenterPinnedPool {
			t.Errorf("grouped issue lost karpenter_pinned_pool fact: %+v", got[0].DiagnosticContext)
		}
	})

	t.Run("siblings sharing first 3 taints but differing on 4th taint neutralize rollup and return per-pod diagnosis on drilldown", func(t *testing.T) {
		shared3 := []corev1.Taint{
			{Key: "a", Effect: corev1.TaintEffectNoSchedule},
			{Key: "b", Effect: corev1.TaintEffectNoSchedule},
			{Key: "c", Effect: corev1.TaintEffectNoSchedule},
		}
		podD := notReadyDet
		podD.Name = "train-d"
		podD.Message = `Pod targets Karpenter NodePool "gpu-ready" but does not tolerate taints a:NoSchedule, b:NoSchedule, c:NoSchedule (+1 more) (0/12 nodes available)`
		podD.Cause = `Karpenter NodePool "gpu-ready" is Ready and matches the pod's declared selector/affinity, but declares permanent taints a:NoSchedule, b:NoSchedule, c:NoSchedule (+1 more) that the pod does not tolerate.`
		podD.Action = `Add matching tolerations for a:NoSchedule, b:NoSchedule, c:NoSchedule (+1 more) to the pod spec (or workload template) if this workload is intended for Karpenter NodePool "gpu-ready"; otherwise update its placement to target another pool.`
		podD.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint,
			Pools: []capacitymodel.PinnedNodePoolBlocker{{
				PoolName:          "gpu-ready",
				UntoleratedTaints: append(append([]corev1.Taint(nil), shared3...), corev1.Taint{Key: "d", Effect: corev1.TaintEffectNoSchedule}),
			}},
		}
		podE := podD
		podE.Name = "train-e"
		podE.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint,
			Pools: []capacitymodel.PinnedNodePoolBlocker{{
				PoolName:          "gpu-ready",
				UntoleratedTaints: append(append([]corev1.Taint(nil), shared3...), corev1.Taint{Key: "e", Effect: corev1.TaintEffectNoSchedule}),
			}},
		}

		allowAll := RelatedIssueOptions{
			CanReadEvidence: func(EvidenceRead) bool { return true },
			CanReadRelated:  func(Ref) bool { return true },
		}
		depRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{podD, podE}}, allowAll, "apps", "Deployment", "ml", "train")
		if len(depRelated) != 1 || !strings.Contains(depRelated[0].Message, "mixed scheduling blockers") {
			t.Fatalf("Deployment RelatedIssues = %+v, want neutralized mixed scheduling blockers", depRelated)
		}
		if depRelated[0].Cause != "" || depRelated[0].Action != "" {
			t.Errorf("neutralized mixed Deployment row must not keep shared Cause/Action: cause=%q action=%q", depRelated[0].Cause, depRelated[0].Action)
		}
		podDRelated := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{podD, podE}}, allowAll, "", "Pod", "ml", "train-d")
		if len(podDRelated) != 1 || podDRelated[0].Name != "train-d" || strings.Contains(podDRelated[0].Message, "mixed scheduling blockers") {
			t.Fatalf("Pod drilldown = %+v, want train-d's own diagnosis", podDRelated)
		}
	})

	t.Run("nested UnhealthyDependents on NodeClassReady surfaces concrete condition detail in DiagnosticContext fact", func(t *testing.T) {
		nested := notReadyDet
		nested.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolNotReady,
			Pools: []capacitymodel.PinnedNodePoolBlocker{{
				PoolName:           "gpu-sg",
				ReadyConditionType: "NodeClassReady",
				ReadyReason:        "UnhealthyDependents",
				ReadyMessage:       "SecurityGroupsReady=False",
			}},
		}
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{nested}}, Filters{
			Grouped:         true,
			CanReadEvidence: func(EvidenceRead) bool { return true },
		})
		if len(got) != 1 || got[0].DiagnosticContext == nil || len(got[0].DiagnosticContext.Facts) == 0 {
			t.Fatalf("expected karpenter_pinned_pool fact, got %+v", got)
		}
		factMsg := got[0].DiagnosticContext.Facts[0].Message
		if strings.Contains(factMsg, "UnhealthyDependents") || !strings.Contains(factMsg, "NodeClassReady: SecurityGroupsReady=False") {
			t.Errorf("fact message = %q, want NodeClassReady: SecurityGroupsReady=False", factMsg)
		}
	})
}

func TestForEvidence_AllowUnfilteredPreservesSchedulingBlockerForMemoProjection(t *testing.T) {
	now := time.Now().UTC()
	det := k8s.Detection{
		Kind:                                  "Pod",
		Namespace:                             "ml",
		Name:                                  "train-1",
		Severity:                              "high",
		Reason:                                "Unschedulable",
		Message:                               `Targeted Karpenter NodePool "gpu-broken" is NotReady (0/4 nodes available)`,
		RawMessage:                            "0/4 nodes are available: 4 node(s) didn't match Pod's node affinity/selector.",
		Cause:                                 `Pod targets Karpenter NodePool "gpu-broken", which exists but is NotReady.`,
		Action:                                `Inspect NodePool "gpu-broken".`,
		OnsetAt:                               now.Add(-3 * time.Minute),
		CapacityRelevant:                      true,
		SchedulingBlocker:                     &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
		SchedulingPodUID:                      "uid-1",
		SuppressSchedulingBlockerWhenVerified: true,
		RequiredReads:                         []issuesapi.EvidenceRead{{Group: karpenter.Group, Resource: "nodepools", Verb: "list"}},
		Degraded: &issuesapi.DegradedFinding{
			Message:          "no node has karpenter.sh/nodepool=gpu-broken (0/4 nodes available)",
			Action:           "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			KeepSubjectOnset: true,
			ClearRawMessage:  true,
		},
	}

	// Shared memo compose (AllowUnfilteredEvidence=true, CanReadEvidence=nil) MUST keep SchedulingBlocker intact.
	memoFlat := Compose(&fakeProvider{scheduling: []k8s.Detection{det}}, Filters{
		AllowUnfilteredEvidence: true,
	})
	if len(memoFlat) != 1 {
		t.Fatalf("memoFlat = %d, want 1", len(memoFlat))
	}
	if memoFlat[0].SchedulingBlocker == nil || memoFlat[0].SchedulingBlocker.Value != "gpu-broken" {
		t.Fatalf("unfiltered memo prematurely wiped SchedulingBlocker: %+v", memoFlat[0].SchedulingBlocker)
	}

	// Authorized per-user projection suppresses SchedulingBlocker.
	authorized, ok := ForEvidence(memoFlat[0], func(EvidenceRead) bool { return true }, false)
	if !ok {
		t.Fatal("authorized projection unexpectedly withheld")
	}
	if authorized.SchedulingBlocker != nil {
		t.Errorf("authorized caller should have SchedulingBlocker suppressed, got %+v", authorized.SchedulingBlocker)
	}

	// Denied per-user projection degrades and preserves SchedulingBlocker (zero existence oracle).
	denied, ok := ForEvidence(memoFlat[0], func(read EvidenceRead) bool { return read.Group != karpenter.Group }, false)
	if !ok {
		t.Fatal("denied projection unexpectedly withheld")
	}
	if denied.SchedulingBlocker == nil || denied.SchedulingBlocker.Value != "gpu-broken" {
		t.Errorf("denied caller must preserve SchedulingBlocker from memo, got %+v", denied.SchedulingBlocker)
	}
	if denied.RawMessage != "" {
		t.Errorf("denied caller leaked RawMessage = %q", denied.RawMessage)
	}
}
