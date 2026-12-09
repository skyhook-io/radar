package server

import (
	"fmt"
	"strings"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	apiruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// workloadHealthDirectClaimMatcher evaluates claim attribution against a
// spoke object without coupling workload_health.go to any specific GitOps tool.
type workloadHealthDirectClaimMatcher interface {
	MatchDirect(suppliedUID string, obj apiruntime.Object) (health.ClaimAttribution, bool)
}

// workloadHealthHelmClaimMatcher evaluates claim attribution for a Helm release
// given whether storage proof was positively verified.
type workloadHealthHelmClaimMatcher interface {
	MatchHelm(verifiedStorage bool) health.ClaimAttribution
}

// sveltosWorkloadExpectedOwner carries Sveltos's expected spoke ownership stamp.
type sveltosWorkloadExpectedOwner struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	RegisteredCluster string `json:"registeredCluster,omitempty"`
}

// sveltosDirectClaimAdapter validates Sveltos's direct-ref claim input and
// matches spoke objects using pkg/gitops's Sveltos stamp parser.
type sveltosDirectClaimAdapter struct {
	ownerBinding string
	expected     *sveltosWorkloadExpectedOwner
}

func newSveltosDirectClaimAdapter(ownerBinding string, expected *sveltosWorkloadExpectedOwner) (sveltosDirectClaimAdapter, error) {
	if err := validateSveltosOwnerBinding(ownerBinding); err != nil {
		return sveltosDirectClaimAdapter{}, err
	}
	var norm *sveltosWorkloadExpectedOwner
	if expected != nil {
		okind := strings.TrimSpace(expected.Kind)
		oname := strings.TrimSpace(expected.Name)
		ocluster := strings.TrimSpace(expected.RegisteredCluster)
		if len(okind) > maxWorkloadHealthNameLength || len(oname) > maxWorkloadHealthNameLength || len(ocluster) > maxWorkloadHealthNameLength {
			return sveltosDirectClaimAdapter{}, fmt.Errorf("expectedOwner fields exceed maximum length")
		}
		norm = &sveltosWorkloadExpectedOwner{Kind: okind, Name: oname, RegisteredCluster: ocluster}
	}
	return sveltosDirectClaimAdapter{ownerBinding: ownerBinding, expected: norm}, nil
}

func (a sveltosDirectClaimAdapter) dedupKey() (ownerKind, ownerName, regCluster, ownerBinding string) {
	if a.expected != nil {
		return a.expected.Kind, a.expected.Name, a.expected.RegisteredCluster, a.ownerBinding
	}
	return "", "", "", a.ownerBinding
}

func (a sveltosDirectClaimAdapter) MatchDirect(suppliedUID string, obj apiruntime.Object) (health.ClaimAttribution, bool) {
	if a.ownerBinding == "mismatch" {
		return health.ClaimContradictory, false
	}
	if obj == nil {
		if a.ownerBinding == "bound" && a.expected != nil && a.expected.Kind != "" && a.expected.Name != "" {
			return health.ClaimBound, false
		}
		return health.ClaimUnverified, false
	}
	acc, err := apimeta.Accessor(obj)
	if err != nil {
		return health.ClaimUnverified, false
	}
	if suppliedUID != "" && string(acc.GetUID()) != "" && string(acc.GetUID()) != suppliedUID {
		return health.ClaimContradictory, false
	}

	ann := acc.GetAnnotations()
	stamp := gitops.ParseSveltosStamp(ann)
	var claimKind, claimName, claimCluster string
	for _, c := range gitops.Claims(resourceid.Ref{}, acc.GetLabels(), ann) {
		if c.Source == gitops.ClaimSveltosProfile {
			claimKind, claimName, claimCluster = c.Manager.Kind, c.Manager.Name, c.RegisteredCluster
			break
		}
	}
	if a.expected != nil {
		if (a.expected.Kind != "" && stamp.OwnerKind != "" && stamp.OwnerKind != a.expected.Kind) ||
			(a.expected.Name != "" && stamp.OwnerName != "" && stamp.OwnerName != a.expected.Name) ||
			(a.expected.RegisteredCluster != "" && stamp.RegisteredCluster != "" && stamp.RegisteredCluster != a.expected.RegisteredCluster) {
			return health.ClaimContradictory, false
		}
	}
	if a.ownerBinding != "bound" || a.expected == nil || a.expected.Kind == "" || a.expected.Name == "" || claimKind != a.expected.Kind || claimName != a.expected.Name {
		return health.ClaimUnverified, false
	}
	if a.expected.RegisteredCluster != "" {
		if claimCluster == "" {
			return health.ClaimUnverified, false
		}
		return health.ClaimBound, true
	}
	return health.ClaimBound, false
}

// sveltosHelmClaimAdapter interprets Sveltos's management ownerBinding for Helm claims.
type sveltosHelmClaimAdapter struct {
	ownerBinding string
}

func newSveltosHelmClaimAdapter(ownerBinding string) (sveltosHelmClaimAdapter, error) {
	if err := validateSveltosOwnerBinding(ownerBinding); err != nil {
		return sveltosHelmClaimAdapter{}, err
	}
	return sveltosHelmClaimAdapter{ownerBinding: ownerBinding}, nil
}

func (a sveltosHelmClaimAdapter) MatchHelm(verifiedStorage bool) health.ClaimAttribution {
	if a.ownerBinding == "mismatch" {
		return health.ClaimContradictory
	}
	if a.ownerBinding == "bound" && verifiedStorage {
		return health.ClaimBound
	}
	return health.ClaimUnverified
}

func validateSveltosOwnerBinding(v string) error {
	if v == "" || v == "bound" || v == "unverified" || v == "mismatch" {
		return nil
	}
	return fmt.Errorf("ownerBinding %q is invalid", v)
}
