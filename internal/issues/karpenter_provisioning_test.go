package issues

import (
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
		Kind:       "Pod",
		Namespace:  "ml",
		Name:       "train-abc12",
		OwnerGroup: "apps",
		OwnerKind:  "Deployment",
		OwnerName:  "train",
		Severity:   "high",
		Reason:     "Unschedulable",
		Message:    `Waiting for Karpenter NodePool "gpu-batch-ready" to provision — recent launches failed (VcpuLimitExceeded ×4) (0/12 nodes available)`,
		RawMessage: "0/12 nodes are available: 12 node(s) didn't match Pod's node affinity/selector.",
		Cause:      `Pod is waiting for Karpenter NodePool "gpu-batch-ready" to provision capacity, but recent launches failed (VcpuLimitExceeded ×4).`,
		Action:     `Inspect NodePool "gpu-batch-ready" in Capacity Activity and resolve the cloud launch failure (quota, instance capacity, or NodeClass/pool constraints); keep the pod's placement unless you intend to move it to another pool.`,
		OnsetAt:    now.Add(-5 * time.Minute),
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
		RequiredReads: []issuesapi.EvidenceRead{
			{Group: karpenter.Group, Resource: "nodepools", Verb: "list"},
			{Group: karpenter.Group, Resource: "nodeclaims", Verb: "list"},
		},
		Degraded: &issuesapi.DegradedFinding{
			Message:          "no node has karpenter.sh/nodepool=gpu-batch-ready (0/12 nodes available)",
			Action:           "No node matches the pod's nodeSelector/affinity — relax it, or label (or add) a matching node.",
			KeepSubjectOnset: true,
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
	})

	t.Run("caller denied NodePools degrades cleanly and strips hidden pool facts", func(t *testing.T) {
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
	})
}
