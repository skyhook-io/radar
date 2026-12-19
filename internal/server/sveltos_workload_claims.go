package server

import (
	"fmt"
	"strings"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	apiruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/workloadhealthapi"
)

// sveltosDirectClaim validates Sveltos's direct-ref claim input and
// matches spoke objects using pkg/gitops's Sveltos stamp parser.
type sveltosDirectClaim struct {
	ownerBinding string
	expected     *workloadhealthapi.ExpectedOwner
}

func newSveltosDirectClaim(ownerBinding string, expected *workloadhealthapi.ExpectedOwner) (sveltosDirectClaim, error) {
	if err := validateSveltosOwnerBinding(ownerBinding); err != nil {
		return sveltosDirectClaim{}, err
	}
	var norm *workloadhealthapi.ExpectedOwner
	if expected != nil {
		okind := strings.TrimSpace(expected.Kind)
		oname := strings.TrimSpace(expected.Name)
		ocluster := strings.TrimSpace(expected.RegisteredCluster)
		if len(okind) > maxWorkloadHealthNameLength || len(oname) > maxWorkloadHealthNameLength || len(ocluster) > maxWorkloadHealthNameLength {
			return sveltosDirectClaim{}, fmt.Errorf("expectedOwner fields exceed maximum length")
		}
		norm = &workloadhealthapi.ExpectedOwner{Kind: okind, Name: oname, RegisteredCluster: ocluster}
	}
	return sveltosDirectClaim{ownerBinding: ownerBinding, expected: norm}, nil
}

func (a sveltosDirectClaim) dedupKey() (ownerKind, ownerName, regCluster, ownerBinding string) {
	if a.expected != nil {
		return a.expected.Kind, a.expected.Name, a.expected.RegisteredCluster, a.ownerBinding
	}
	return "", "", "", a.ownerBinding
}

func (a sveltosDirectClaim) MatchDirect(suppliedUID string, obj apiruntime.Object) (health.ClaimAttribution, bool) {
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

	stamp := gitops.ParseSveltosStamp(acc.GetAnnotations())
	if a.expected != nil {
		if (a.expected.Kind != "" && stamp.OwnerKind != "" && stamp.OwnerKind != a.expected.Kind) ||
			(a.expected.Name != "" && stamp.OwnerName != "" && stamp.OwnerName != a.expected.Name) ||
			(a.expected.RegisteredCluster != "" && stamp.RegisteredCluster != "" && stamp.RegisteredCluster != a.expected.RegisteredCluster) {
			return health.ClaimContradictory, false
		}
	}
	validOwnerKind := stamp.OwnerKind == "ClusterProfile" || stamp.OwnerKind == "Profile"
	if a.ownerBinding != "bound" || a.expected == nil || a.expected.Kind == "" || a.expected.Name == "" ||
		!validOwnerKind || stamp.OwnerKind != a.expected.Kind || stamp.OwnerName != a.expected.Name {
		return health.ClaimUnverified, false
	}
	if a.expected.RegisteredCluster != "" && stamp.RegisteredCluster != "" {
		return health.ClaimBound, true
	}
	return health.ClaimBound, false
}

// sveltosHelmClaim interprets Sveltos's management ownerBinding for Helm claims.
type sveltosHelmClaim struct {
	ownerBinding string
}

func newSveltosHelmClaim(ownerBinding string) (sveltosHelmClaim, error) {
	if err := validateSveltosOwnerBinding(ownerBinding); err != nil {
		return sveltosHelmClaim{}, err
	}
	return sveltosHelmClaim{ownerBinding: ownerBinding}, nil
}

func (a sveltosHelmClaim) MatchHelm(verifiedStorage bool) health.ClaimAttribution {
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
