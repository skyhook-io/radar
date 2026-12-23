package health

import (
	"cmp"
	"slices"
	"time"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// ManagedHealthResponse contains the caller-visible workload health rollups and read coverage.
type ManagedHealthResponse struct {
	ObservedAt time.Time                  `json:"observedAt"`
	Rollups    []ManagedHealthRollup      `json:"rollups"`
	Coverage   resourceapi.SearchCoverage `json:"coverage"`
}

// HelmOwner identifies the Helm release recorded on a workload.
type HelmOwner struct {
	ReleaseNamespace string `json:"releaseNamespace"`
	ReleaseName      string `json:"releaseName"`
}

// ManagedOwners contains the supported owner stamps recorded on a workload.
type ManagedOwners struct {
	Helm HelmOwner `json:"helm,omitzero"`
}

// WorkloadOwners reads the owner stamps from a workload's annotations.
func WorkloadOwners(annotations map[string]string) ManagedOwners {
	var owners ManagedOwners
	for _, claim := range gitops.Claims(resourceid.Ref{}, nil, annotations) {
		if claim.Source == gitops.ClaimHelmRelease {
			owners.Helm = HelmOwner{claim.Manager.Namespace, claim.Manager.Name}
		}
	}
	return owners
}

// ManagedWorkload pairs a graded workload with its identity and owner stamps.
type ManagedWorkload struct {
	Owners ManagedOwners
	Ref    resourceid.Ref
	Grade  WorkloadGrade
}

// ManagedHealthRollup summarizes observed health for one set of owner stamps.
type ManagedHealthRollup struct {
	Owners     ManagedOwners `json:"owners"`
	Level      FleetLevel    `json:"level"`
	Checked    int           `json:"checked"`
	NotHealthy int           `json:"notHealthy"`
	NotGraded  int           `json:"notGraded"`
	Worst      *ManagedWorst `json:"worst,omitempty"`
}

// ManagedWorst identifies the worst observed workload in a rollup.
type ManagedWorst struct {
	resourceid.Ref
	Reason string `json:"reason,omitempty"`
}

// GroupManagedHealth rolls up workloads that carry the same owner stamps.
func GroupManagedHealth(workloads []ManagedWorkload) []ManagedHealthRollup {
	groups := make(map[ManagedOwners]*ManagedHealthRollup)
	for _, w := range workloads {
		if w.Owners == (ManagedOwners{}) {
			continue
		}
		r := groups[w.Owners]
		if r == nil {
			r = &ManagedHealthRollup{Owners: w.Owners, Level: FleetUnknown}
			groups[w.Owners] = r
		}
		level := w.Grade.Level
		if fleetLevelRank(level) < 0 {
			r.NotGraded++
			continue
		}
		r.Checked++
		if level == FleetDegraded || level == FleetUnhealthy {
			r.NotHealthy++
		}
		if level == FleetDegraded || level == FleetUnhealthy || level == FleetProgressing {
			if r.Worst == nil || cmp.Or(
				cmp.Compare(fleetLevelRank(r.Level), fleetLevelRank(level)),
				cmp.Compare(w.Ref.Kind, r.Worst.Kind),
				cmp.Compare(w.Ref.Group, r.Worst.Group),
				cmp.Compare(w.Ref.Namespace, r.Worst.Namespace),
				cmp.Compare(w.Ref.Name, r.Worst.Name),
			) < 0 {
				r.Worst = &ManagedWorst{Ref: w.Ref, Reason: w.Grade.Reason}
			}
		}
		// Select the worst workload against the previous rollup level.
		r.Level = worseFleetLevel(r.Level, level)
	}
	out := make([]ManagedHealthRollup, 0, len(groups))
	for _, r := range groups {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b ManagedHealthRollup) int {
		return cmp.Or(cmp.Compare(a.Owners.Helm.ReleaseNamespace, b.Owners.Helm.ReleaseNamespace),
			cmp.Compare(a.Owners.Helm.ReleaseName, b.Owners.Helm.ReleaseName))
	})
	return out
}
