// Package workloadhealthapi defines the JSON contract of Radar's
// POST /api/workloads/health. It is data-only so Radar Hub can send requests
// and read answers with the same types Radar serves.
package workloadhealthapi

import (
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// Request asks for the health of single resources and of everything Helm
// releases contain.
type Request struct {
	Items        []Item        `json:"items,omitempty"`
	HelmReleases []HelmRelease `json:"helmReleases,omitempty"`
}

// Item names one resource. Without Ref.UID, the resource currently holding the
// name is graded.
type Item struct {
	// ClaimID is the caller's own ID for this entry. Answers refer to the entry
	// only by it, so callers give each entry a distinct one.
	ClaimID       string                 `json:"claimId"`
	Ref           health.RollupMemberRef `json:"ref"`
	ExpectedOwner *ExpectedOwner         `json:"expectedOwner,omitempty"`
	// OwnerBinding is what the management cluster concluded: bound, unverified
	// or mismatch. Anything but bound keeps the health unverified.
	OwnerBinding string `json:"ownerBinding,omitempty"`
}

// ExpectedOwner is the Sveltos profile the resource's annotations should name.
type ExpectedOwner struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	RegisteredCluster string `json:"registeredCluster,omitempty"`
}

// HelmRelease names a release by the namespace Helm stores it in. ClaimID and
// OwnerBinding mean the same as on Item.
type HelmRelease struct {
	ClaimID          string `json:"claimId"`
	StorageNamespace string `json:"storageNamespace"`
	ReleaseName      string `json:"releaseName"`
	OwnerBinding     string `json:"ownerBinding,omitempty"`
}

// Response holds the graded members and what could not be answered. A claim
// missing from Members, DeniedClaims and TruncatedDirectClaims has no verdict.
type Response struct {
	ObservedAt string `json:"observedAt"`
	// SessionGen identifies Radar's cluster connection, so a caller can tell
	// whether two answers describe the same one.
	SessionGen   string                `json:"sessionGen,omitempty"`
	Members      []health.RollupMember `json:"members"`
	DeniedClaims []DeniedClaim         `json:"deniedClaims"`
	HelmReleases []HelmReleaseResult   `json:"helmReleases"`
	// TruncatedDirectClaims lists Items whose member the response size limit dropped.
	TruncatedDirectClaims []string              `json:"truncatedDirectClaims,omitempty"`
	Coverage              *resourceapi.Coverage `json:"coverage"`
}

// DeniedClaim is an entry the caller may not read.
type DeniedClaim struct {
	ClaimID string          `json:"claimId"`
	Source  string          `json:"source"`
	Code    readreason.Code `json:"code"`
}

// HelmReleaseResult says whether Members holds everything the release contains.
type HelmReleaseResult struct {
	ClaimID  string              `json:"claimId"`
	Coverage HelmReleaseCoverage `json:"coverage"`
}

// HelmReleaseCoverage is complete or partial, with the reasons when partial.
type HelmReleaseCoverage struct {
	Status            string   `json:"status"`
	IncompleteReasons []string `json:"incompleteReasons,omitempty"`
}
