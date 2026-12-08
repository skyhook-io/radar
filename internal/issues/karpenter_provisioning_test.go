package issues

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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
