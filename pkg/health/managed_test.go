package health

import (
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestGroupManagedHealth(t *testing.T) {
	web := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "shop", ReleaseName: "web"}}
	worker := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "shop", ReleaseName: "worker"}}
	ungraded := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "tools", ReleaseName: "web"}}
	ref := func(name string) resourceid.Ref {
		return resourceid.NewRef("apps", "Deployment", "shop", name)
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
		{"separate releases", []ManagedWorkload{
			workload(ungraded, "api", FleetUnknown), workload(worker, "worker", FleetNeutral), workload(web, "web", FleetHealthy),
		}, []ManagedHealthRollup{
			{Owners: web, Level: FleetHealthy, Checked: 1},
			{Owners: worker, Level: FleetNeutral, Checked: 1},
			{Owners: ungraded, Level: FleetUnknown, NotGraded: 1},
		}},
		{"mixed grades and deterministic worst", []ManagedWorkload{
			workload(web, "z", FleetUnhealthy), workload(web, "b", FleetDegraded), workload(web, "a", FleetUnhealthy),
			workload(web, "c", FleetProgressing), workload(web, "d", FleetHealthy), workload(web, "e", FleetNeutral),
			workload(web, "f", FleetUnknown),
		}, []ManagedHealthRollup{
			{Owners: web, Level: FleetUnhealthy, Checked: 6, NotHealthy: 3, NotGraded: 1,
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
