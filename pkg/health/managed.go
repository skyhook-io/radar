package health

import (
	"cmp"
	"slices"
	"time"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// ManagedHealthResponse contains the caller-visible workload health rollups and read coverage.
type ManagedHealthResponse struct {
	// ObservedAt is when the workloads were graded. The cached objects can be older.
	ObservedAt time.Time                  `json:"observedAt"`
	Rollups    []ManagedHealthRollup      `json:"rollups"`
	Coverage   resourceapi.SearchCoverage `json:"coverage"`
}

// HelmOwner is the Helm release a workload's annotations name.
type HelmOwner struct {
	// ReleaseNamespace is empty when the annotations give only a name.
	ReleaseNamespace string `json:"releaseNamespace"`
	ReleaseName      string `json:"releaseName"`
}

// ManagedOwners contains the supported owner stamps recorded on a workload.
type ManagedOwners struct {
	Helm    HelmOwner     `json:"helm,omitzero"`
	Sveltos sveltos.Owner `json:"sveltos,omitzero"`
}

// WorkloadOwners reads the owner stamps from a workload's annotations.
func WorkloadOwners(annotations map[string]string) ManagedOwners {
	release := gitops.HelmReleaseFromAnnotations(annotations)
	return ManagedOwners{
		Helm:    HelmOwner{ReleaseNamespace: release.Namespace, ReleaseName: release.Name},
		Sveltos: sveltos.OwnerFromAnnotations(annotations),
	}
}

// ManagedWorkload pairs a graded workload with its identity and owner stamps.
type ManagedWorkload struct {
	Owners ManagedOwners
	Ref    resourceid.Ref
	Grade  WorkloadGrade
	// PodsNotRead is set when Pods the grade would use couldn't be read,
	// directly or through their ReplicaSets or Jobs.
	PodsNotRead bool
}

// ManagedHealthRollup summarizes the workloads carrying one combination of owner
// stamps. Workloads of one owner can span several rollups when they differ in
// another owner, so a consumer asking about one owner merges its rollups: add the
// counts, and take the worst Level of those with Graded > 0. WorseOf over all of
// them is wrong, because it ranks an ungraded rollup above a healthy one.
//
// Graded + NotGraded is every workload in the rollup. Impaired and Progressing
// are separate parts of Graded.
type ManagedHealthRollup struct {
	Owners    ManagedOwners `json:"owners"`
	Level     Level         `json:"level"`     // worst graded workload; unknown when none was graded
	Graded    int           `json:"graded"`    // given a level, neutral included
	NotGraded int           `json:"notGraded"` // status too incomplete to give a level
	Impaired  int           `json:"impaired"`  // degraded or unhealthy
	// Progressing counts workloads still rolling out, starting or running to
	// completion with nothing wrong found.
	Progressing int `json:"progressing"`
	// PodsNotRead counts workloads whose Pods couldn't be read, so a failure only
	// their Pods show is missed, and a shortfall of starting Pods reads as one.
	// They can be graded or not.
	PodsNotRead int           `json:"podsNotRead"`
	Worst       *ManagedWorst `json:"worst,omitempty"` // set when impaired > 0
}

// ManagedWorst identifies the worst degraded or unhealthy workload in a rollup.
type ManagedWorst struct {
	resourceid.Ref
	// Reason is text to show, not a closed set: it can come from a Pod, from the
	// workload's controller or from Radar.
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
		if w.PodsNotRead {
			r.PodsNotRead++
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
			r.Impaired++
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
		if r.Graded == 0 {
			r.Level = level
		}
		r.Graded++
		r.Level = WorseOf(r.Level, level)
	}
	out := make([]ManagedHealthRollup, 0, len(groups))
	for _, r := range groups {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b ManagedHealthRollup) int {
		// Truncation drops the tail, so keep releases ahead of Sveltos-only rows.
		x, y := a.Owners, b.Owners
		if x.Helm.ReleaseName == "" && y.Helm.ReleaseName != "" {
			return 1
		}
		if y.Helm.ReleaseName == "" && x.Helm.ReleaseName != "" {
			return -1
		}
		return cmp.Or(
			cmp.Compare(x.Helm.ReleaseNamespace, y.Helm.ReleaseNamespace),
			cmp.Compare(x.Helm.ReleaseName, y.Helm.ReleaseName),
			cmp.Compare(x.Sveltos.Profile.Kind, y.Sveltos.Profile.Kind),
			cmp.Compare(x.Sveltos.Profile.Namespace, y.Sveltos.Profile.Namespace),
			cmp.Compare(x.Sveltos.Profile.Name, y.Sveltos.Profile.Name),
			cmp.Compare(x.Sveltos.Cluster.Kind, y.Sveltos.Cluster.Kind),
			cmp.Compare(x.Sveltos.Cluster.Namespace, y.Sveltos.Cluster.Namespace),
			cmp.Compare(x.Sveltos.Cluster.Name, y.Sveltos.Cluster.Name),
			cmp.Compare(x.Sveltos.DeploymentType, y.Sveltos.DeploymentType),
		)
	})
	return out
}
