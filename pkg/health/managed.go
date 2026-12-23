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
	// WithoutPods is set when Pod evidence the grade would use couldn't be read.
	WithoutPods bool
}

// ManagedHealthRollup summarizes the workloads carrying one combination of owner
// stamps. Workloads of one owner can span several rollups when they differ in
// another owner, so a consumer asking about one owner merges its rollups.
type ManagedHealthRollup struct {
	Owners     ManagedOwners `json:"owners"`
	Level      Level         `json:"level"` // worst checked workload; unknown when none was checked
	Checked    int           `json:"checked"`
	NotHealthy int           `json:"notHealthy"` // of checked, degraded or unhealthy
	NotGraded  int           `json:"notGraded"`  // not in checked: status too incomplete to grade
	// Progressing counts checked workloads still rolling out, starting or
	// running to completion. It never overlaps NotHealthy.
	Progressing int `json:"progressing"`
	// WithoutPods counts workloads whose Pods couldn't be read, so a failure only
	// their Pods show is missed, and a shortfall of starting Pods reads as one.
	WithoutPods int           `json:"withoutPods"`
	Worst       *ManagedWorst `json:"worst,omitempty"` // set when notHealthy > 0
}

// ManagedWorst identifies the worst degraded or unhealthy workload in a rollup.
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
			r = &ManagedHealthRollup{Owners: w.Owners, Level: LevelUnknown}
			groups[w.Owners] = r
		}
		if w.WithoutPods {
			r.WithoutPods++
		}
		level := w.Grade.Level
		if level == LevelUnknown {
			r.NotGraded++
			continue
		}
		if w.Grade.Progressing {
			r.Progressing++
		}
		if isImpaired(level) {
			r.NotHealthy++
			if r.Worst == nil || cmp.Or(
				cmp.Compare(Rank(r.Level), Rank(level)),
				cmp.Compare(w.Ref.Kind, r.Worst.Kind),
				cmp.Compare(w.Ref.Group, r.Worst.Group),
				cmp.Compare(w.Ref.Namespace, r.Worst.Namespace),
				cmp.Compare(w.Ref.Name, r.Worst.Name),
			) < 0 {
				r.Worst = &ManagedWorst{Ref: w.Ref, Reason: w.Grade.Reason}
			}
		}
		if r.Checked == 0 {
			r.Level = level
		}
		r.Checked++
		r.Level = WorseOf(r.Level, level)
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
