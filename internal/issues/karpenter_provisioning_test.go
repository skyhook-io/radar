package issues

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	capacitymodel "github.com/skyhook-io/radar/internal/capacity"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/capacityapi"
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
				Reasons:        []capacityapi.ActionReasonCount{{Reason: "VcpuLimitExceeded", Count: 4}},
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
	denyNodePools := func(read EvidenceRead) bool { return read.Group != karpenter.Group }
	allowAll := RelatedIssueOptions{CanReadEvidence: func(EvidenceRead) bool { return true }, CanReadRelated: func(Ref) bool { return true }}
	denyOpts := RelatedIssueOptions{CanReadEvidence: denyNodePools, CanReadRelated: func(Ref) bool { return true }}

	notReadyDet := k8s.Detection{
		Kind: "Pod", Namespace: "ml", Name: "train-abc12",
		OwnerGroup: "apps", OwnerKind: "Deployment", OwnerName: "train",
		Severity: "high", Reason: "Unschedulable",
		Message:          `Targeted Karpenter NodePool "gpu-broken" is NotReady (ec2nodeclasses.karpenter.k8s.aws "gpu" is forbidden: cannot get) (0/12 nodes available)`,
		RawMessage:       "0/12 nodes are available: 12 node(s) didn't match Pod's node affinity/selector.",
		Cause:            `Pod targets Karpenter NodePool "gpu-broken", which exists but is NotReady (NodeClassNotReady).`,
		Action:           `Inspect NodePool "gpu-broken" and its referenced NodeClass.`,
		OnsetAt:          now.Add(-5 * time.Minute),
		CapacityRelevant: true,
		KarpenterPinnedPool: &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolNotReady, PoolName: "gpu-broken", ReadyReason: "NodeClassNotReady",
		},
		SchedulingBlocker:                     &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
		SchedulingPodUID:                      "pod-uid-1",
		SuppressSchedulingBlockerWhenVerified: true,
		RequiredReads:                         []issuesapi.EvidenceRead{{Group: karpenter.Group, Resource: "nodepools", Verb: "list"}},
		Degraded: &issuesapi.DegradedFinding{
			Message:          "no node has karpenter.sh/nodepool=gpu-broken (0/12 nodes available)",
			Action:           "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			KeepSubjectOnset: true, ClearRawMessage: true,
		},
	}
	absentDet := k8s.Detection{
		Kind: "Pod", Namespace: "ml", Name: "train-abc12",
		OwnerGroup: "apps", OwnerKind: "Deployment", OwnerName: "train",
		Severity: "high", Reason: "Unschedulable",
		Message:           "no node has karpenter.sh/nodepool=gpu-broken (0/12 nodes available)",
		Action:            "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
		OnsetAt:           now.Add(-5 * time.Minute),
		CapacityRelevant:  true,
		SchedulingBlocker: &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
		SchedulingPodUID:  "pod-uid-1",
	}

	t.Run("authorized keeps Unschedulable despite forbidden text, attaches fact, suppresses blocker, and redacts unread NodePool", func(t *testing.T) {
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{notReadyDet}}, Filters{Grouped: true, CanReadEvidence: func(EvidenceRead) bool { return true }})
		if len(got) != 1 || got[0].Reason != "Unschedulable" || got[0].Category != issuesapi.CategoryUnschedulable || got[0].SchedulingBlocker != nil {
			t.Fatalf("unexpected authorized issue: %+v", got)
		}
		if got[0].DiagnosticContext == nil || len(got[0].DiagnosticContext.Facts) == 0 || got[0].DiagnosticContext.Facts[0].Type != factKarpenterPinnedPool {
			t.Fatalf("missing karpenter_pinned_pool fact: %+v", got[0].DiagnosticContext)
		}
		redacted := RedactIssueRelatedRefs(got[0], func(ref Ref) bool { return ref.Kind != karpenter.NodePoolKind })
		if redacted.DiagnosticContext != nil {
			for _, f := range redacted.DiagnosticContext.Facts {
				if f.Type == factKarpenterPinnedPool {
					t.Errorf("RedactIssueRelatedRefs leaked karpenter_pinned_pool: %+v", f)
				}
			}
		}
	})

	t.Run("denied caller matches absent-pool baseline byte-for-byte and survives repeated ForEvidence", func(t *testing.T) {
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{notReadyDet}}, Filters{Grouped: true, CanReadEvidence: denyNodePools})
		absent := Compose(&fakeProvider{scheduling: []k8s.Detection{absentDet}}, Filters{Grouped: true, CanReadEvidence: denyNodePools})
		if len(got) != 1 || len(absent) != 1 || got[0].SchedulingBlocker == nil {
			t.Fatalf("got=%+v absent=%+v", got, absent)
		}
		if reproj, ok := ForEvidence(got[0], denyNodePools, false); !ok || reproj.SchedulingBlocker == nil {
			t.Fatalf("reprojected degraded issue lost SchedulingBlocker: ok=%v blocker=%+v", ok, reproj.SchedulingBlocker)
		}
		got[0].LastSeen, absent[0].LastSeen = now, now
		dJSON, _ := json.Marshal(got[0])
		aJSON, _ := json.Marshal(absent[0])
		if string(dJSON) != string(aJSON) {
			t.Errorf("denied JSON != absent JSON:\ndenied: %s\nabsent: %s", dJSON, aJSON)
		}
	})

	t.Run("mixed rolling-update neutralizes, supports Pod drilldown, and refolds degraded memos with absent-pool parity", func(t *testing.T) {
		taintDet := notReadyDet
		taintDet.Name = "train-zzz99"
		taintDet.Message = `Pod targets Karpenter NodePool "gpu-ready" but does not tolerate taint nvidia.com/gpu=true:NoSchedule (0/12 nodes available)`
		taintDet.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint, PoolName: "gpu-ready",
			UntoleratedTaints: []corev1.Taint{{Key: "nvidia.com/gpu", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
		}
		genericSibling := k8s.Detection{
			Kind: "Pod", Namespace: "ml", Name: "train-aaa00",
			OwnerGroup: "apps", OwnerKind: "Deployment", OwnerName: "train",
			Severity: "high", Reason: "Unschedulable",
			Message: "no node has custom=typo (0/12 nodes available)",
			Action:  "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			OnsetAt: now.Add(-5 * time.Minute),
		}

		// Precomposed unfiltered memo -> RelatedIssuesFrom with denied NodePools refolds to absent-pool baseline.
		flat := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, Filters{AllowUnfilteredEvidence: true})
		grouped := GroupIssues(flat)
		if len(grouped) != 1 || !strings.Contains(grouped[0].Message, "mixed scheduling blockers") {
			t.Fatalf("grouped = %+v, want neutralized mixed headline", grouped)
		}
		memoDenied := RelatedIssuesFrom(flat, grouped, denyOpts, "apps", "Deployment", "ml", "train")
		absentSibling := absentDet
		absentSibling.Name = "train-zzz99"
		absentFlat := Compose(&fakeProvider{scheduling: []k8s.Detection{absentSibling, genericSibling}}, Filters{AllowUnfilteredEvidence: true})
		absentMemo := RelatedIssuesFrom(absentFlat, GroupIssues(absentFlat), denyOpts, "apps", "Deployment", "ml", "train")
		if len(memoDenied) != 1 || len(absentMemo) != 1 {
			t.Fatalf("memoDenied=%d absentMemo=%d", len(memoDenied), len(absentMemo))
		}
		memoDenied[0].LastSeen, absentMemo[0].LastSeen = now, now
		mBytes, _ := json.Marshal(memoDenied[0])
		amBytes, _ := json.Marshal(absentMemo[0])
		if string(mBytes) != string(amBytes) {
			t.Errorf("memoized RelatedIssuesFrom denied JSON != absent:\nmemo:   %s\nabsent: %s", mBytes, amBytes)
		}

		// List-without-get still neutralizes mixed group.
		listOnly := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}, Filters{
			Grouped: true, CanReadEvidence: func(EvidenceRead) bool { return true },
			CanReadRelated: func(ref Ref) bool { return ref.Kind != karpenter.NodePoolKind },
		})
		if len(listOnly) != 1 || !strings.Contains(listOnly[0].Message, "mixed scheduling blockers") {
			t.Errorf("list-without-get = %+v, want mixed headline", listOnly)
		}

		// Pod drilldown returns that Pod's own authorized diagnosis while Deployment stays neutral.
		prov := &fakeProvider{scheduling: []k8s.Detection{taintDet, genericSibling}}
		if dep := RelatedIssues(prov, allowAll, "apps", "Deployment", "ml", "train"); len(dep) != 1 || !strings.Contains(dep[0].Message, "mixed scheduling blockers") {
			t.Fatalf("Deployment RelatedIssues = %+v", dep)
		}
		if pod := RelatedIssues(prov, allowAll, "", "Pod", "ml", "train-zzz99"); len(pod) != 1 || !strings.Contains(pod[0].Message, "nvidia.com/gpu=true:NoSchedule") {
			t.Fatalf("Pod drilldown = %+v, want own taint diagnosis", pod)
		}
		if deniedPod := RelatedIssues(prov, denyOpts, "", "Pod", "ml", "train-zzz99"); len(deniedPod) != 1 || strings.Contains(deniedPod[0].Message, "Karpenter") {
			t.Fatalf("denied Pod drilldown leaked pool info: %+v", deniedPod)
		}

		// Partial permission (nodepools allowed, nodes denied) refolds mixed group and still drills into the authorized Pod.
		nodeCheckedSibling := taintDet
		nodeCheckedSibling.Name = "train-nodecheck"
		nodeCheckedSibling.RequiredReads = []issuesapi.EvidenceRead{
			{Group: karpenter.Group, Resource: "nodepools", Verb: "list"},
			{Group: "", Resource: "nodes", Verb: "list"},
		}
		partialFlat := Compose(&fakeProvider{scheduling: []k8s.Detection{taintDet, nodeCheckedSibling}}, Filters{AllowUnfilteredEvidence: true})
		partialOpts := RelatedIssueOptions{
			CanReadEvidence: func(r EvidenceRead) bool { return r.Resource != "nodes" },
			CanReadRelated:  func(Ref) bool { return true },
		}
		if partialPod := RelatedIssuesFrom(partialFlat, GroupIssues(partialFlat), partialOpts, "", "Pod", "ml", "train-zzz99"); len(partialPod) != 1 || !strings.Contains(partialPod[0].Message, "nvidia.com/gpu=true:NoSchedule") {
			t.Fatalf("partial-permission Pod drilldown = %+v, want own taint diagnosis", partialPod)
		}
	})

	t.Run("node-count drift stays grouped; 4th-taint disagreement neutralizes without shared Cause/Action", func(t *testing.T) {
		pod1, pod2 := notReadyDet, notReadyDet
		pod1.Name, pod1.Message = "train-a", `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/12 nodes available)`
		pod2.Name, pod2.Message = "train-b", `Targeted Karpenter NodePool "gpu-broken" is NotReady (NodeClassNotReady) (0/13 nodes available)`
		if got := Compose(&fakeProvider{scheduling: []k8s.Detection{pod1, pod2}}, Filters{Grouped: true, CanReadEvidence: func(EvidenceRead) bool { return true }}); len(got) != 1 || strings.Contains(got[0].Message, "mixed") {
			t.Fatalf("node-count drift falsely neutralized siblings: %+v", got)
		}

		shared3 := []corev1.Taint{{Key: "a", Effect: corev1.TaintEffectNoSchedule}, {Key: "b", Effect: corev1.TaintEffectNoSchedule}, {Key: "c", Effect: corev1.TaintEffectNoSchedule}}
		podD := notReadyDet
		podD.Name = "train-d"
		podD.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint, PoolName: "gpu-ready",
			UntoleratedTaints: append(append([]corev1.Taint(nil), shared3...), corev1.Taint{Key: "d", Effect: corev1.TaintEffectNoSchedule}),
		}
		podE := podD
		podE.Name = "train-e"
		podE.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolUntoleratedTaint, PoolName: "gpu-ready",
			UntoleratedTaints: append(append([]corev1.Taint(nil), shared3...), corev1.Taint{Key: "e", Effect: corev1.TaintEffectNoSchedule}),
		}
		dep := RelatedIssues(&fakeProvider{scheduling: []k8s.Detection{podD, podE}}, allowAll, "apps", "Deployment", "ml", "train")
		if len(dep) != 1 || !strings.Contains(dep[0].Message, "mixed scheduling blockers") || dep[0].Cause != "" || dep[0].Action != "" {
			t.Fatalf("4-taint disagreement = %+v, want neutralized row with empty Cause/Action", dep)
		}
	})

	t.Run("nested UnhealthyDependents surfaces concrete detail in DiagnosticContext fact", func(t *testing.T) {
		nested := notReadyDet
		nested.KarpenterPinnedPool = &k8s.KarpenterPinnedPoolDiagnosis{
			Kind: capacitymodel.PinnedNodePoolNotReady, PoolName: "gpu-sg",
			ReadyConditionType: "NodeClassReady", ReadyReason: "UnhealthyDependents", ReadyMessage: "SecurityGroupsReady=False",
		}
		got := Compose(&fakeProvider{scheduling: []k8s.Detection{nested}}, Filters{Grouped: true, CanReadEvidence: func(EvidenceRead) bool { return true }})
		if len(got) != 1 || got[0].DiagnosticContext == nil || !strings.Contains(got[0].DiagnosticContext.Facts[0].Message, "NodeClassReady: SecurityGroupsReady=False") {
			t.Fatalf("nested fact = %+v", got)
		}
	})
}

func TestForEvidence_AllowUnfilteredPreservesSchedulingBlockerForMemoProjection(t *testing.T) {
	det := k8s.Detection{
		Kind: "Pod", Namespace: "ml", Name: "train-1", Severity: "high", Reason: "Unschedulable",
		Message:    `Targeted Karpenter NodePool "gpu-broken" is NotReady (0/4 nodes available)`,
		RawMessage: "0/4 nodes are available: 4 node(s) didn't match Pod's node affinity/selector.",
		OnsetAt:    time.Now().UTC().Add(-3 * time.Minute), CapacityRelevant: true,
		SchedulingBlocker:                     &issuesapi.SchedulingBlocker{Kind: issuesapi.MissingNodeSelectorBlocker, Key: karpenter.NodePoolLabelKey, Value: "gpu-broken"},
		SchedulingPodUID:                      "uid-1",
		SuppressSchedulingBlockerWhenVerified: true,
		RequiredReads:                         []issuesapi.EvidenceRead{{Group: karpenter.Group, Resource: "nodepools", Verb: "list"}},
		Degraded:                              &issuesapi.DegradedFinding{Message: "no node has karpenter.sh/nodepool=gpu-broken (0/4 nodes available)", KeepSubjectOnset: true, ClearRawMessage: true},
	}
	memoFlat := Compose(&fakeProvider{scheduling: []k8s.Detection{det}}, Filters{AllowUnfilteredEvidence: true})
	if len(memoFlat) != 1 || memoFlat[0].SchedulingBlocker == nil {
		t.Fatalf("unfiltered memo prematurely wiped SchedulingBlocker: %+v", memoFlat)
	}
	if auth, ok := ForEvidence(memoFlat[0], func(EvidenceRead) bool { return true }, false); !ok || auth.SchedulingBlocker != nil {
		t.Errorf("authorized caller should suppress SchedulingBlocker: ok=%v blocker=%+v", ok, auth.SchedulingBlocker)
	}
	if denied, ok := ForEvidence(memoFlat[0], func(read EvidenceRead) bool { return read.Group != karpenter.Group }, false); !ok || denied.SchedulingBlocker == nil || denied.RawMessage != "" {
		t.Errorf("denied caller must keep SchedulingBlocker and clear RawMessage: ok=%v blocker=%+v raw=%q", ok, denied.SchedulingBlocker, denied.RawMessage)
	}
}
