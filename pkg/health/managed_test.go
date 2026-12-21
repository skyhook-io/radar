package health

import (
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestGroupManagedHealth(t *testing.T) {
	sveltos := SveltosOwner{OwnerKind: "ClusterProfile", OwnerName: "health-canary", RegisteredCluster: "sveltos/fleet/spoke-b", DeploymentType: "Remote"}
	helm := HelmOwner{ReleaseNamespace: "health-canary", ReleaseName: "web"}
	s := ManagedOwners{Sveltos: sveltos}
	h := ManagedOwners{Helm: helm}
	both := ManagedOwners{Sveltos: sveltos, Helm: helm}
	unstampedCluster := s
	unstampedCluster.Sveltos.RegisteredCluster = ""
	ref := func(name string) resourceid.Ref {
		return resourceid.NewRef("apps", "Deployment", "health-canary", name)
	}
	workload := func(owners ManagedOwners, name string, level FleetLevel) ManagedWorkload {
		return ManagedWorkload{Owners: owners, Ref: ref(name), Grade: WorkloadGrade{Level: level}}
	}
	for _, tt := range []struct {
		name string
		in   []ManagedWorkload
		want []ManagedHealthRollup
	}{
		{"unmanaged", []ManagedWorkload{workload(ManagedOwners{}, "web", FleetUnhealthy)}, []ManagedHealthRollup{}},
		{"disjoint owner sets", []ManagedWorkload{
			workload(both, "web", FleetHealthy), workload(h, "worker", FleetNeutral),
			workload(s, "api", FleetUnknown), workload(unstampedCluster, "other", FleetHealthy),
		}, []ManagedHealthRollup{
			{Owners: h, Level: FleetNeutral, Checked: 1},
			{Owners: unstampedCluster, Level: FleetHealthy, Checked: 1},
			{Owners: s, Level: FleetUnknown, NotGraded: 1},
			{Owners: both, Level: FleetHealthy, Checked: 1},
		}},
		{"mixed grades and deterministic worst", []ManagedWorkload{
			workload(s, "z", FleetUnhealthy), workload(s, "b", FleetDegraded), workload(s, "a", FleetUnhealthy),
			workload(s, "c", FleetProgressing), workload(s, "d", FleetHealthy), workload(s, "e", FleetNeutral),
			workload(s, "f", FleetUnknown),
		}, []ManagedHealthRollup{
			{Owners: s, Level: FleetUnhealthy, Checked: 6, NotHealthy: 3, NotGraded: 1,
				Worst: &ManagedWorst{Ref: ref("a")}},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := GroupManagedHealth(tt.in); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("rollups = %+v, want %+v", got, tt.want)
			}
		})
	}
}
