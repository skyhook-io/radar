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
	workload := func(owners ManagedOwners, name string, level Level) ManagedWorkload {
		return ManagedWorkload{Owners: owners, Ref: ref(name), Grade: WorkloadGrade{Level: level}}
	}
	for _, tt := range []struct {
		name string
		in   []ManagedWorkload
		want []ManagedHealthRollup
	}{
		{"unmanaged", []ManagedWorkload{workload(ManagedOwners{}, "web", LevelUnhealthy)}, []ManagedHealthRollup{}},
		{"separate releases", []ManagedWorkload{
			workload(ungraded, "api", LevelUnknown), workload(worker, "worker", LevelNeutral), workload(web, "web", LevelHealthy),
		}, []ManagedHealthRollup{
			{Owners: web, Level: LevelHealthy, Checked: 1},
			{Owners: worker, Level: LevelNeutral, Checked: 1},
			{Owners: ungraded, Level: LevelUnknown, NotGraded: 1},
		}},
		{"mixed grades and deterministic worst", []ManagedWorkload{
			workload(web, "z", LevelUnhealthy), workload(web, "b", LevelDegraded), workload(web, "a", LevelUnhealthy),
			{Owners: web, Ref: ref("c"), Grade: WorkloadGrade{Level: LevelNeutral, Progressing: true}, WithoutPods: true}, workload(web, "d", LevelHealthy), workload(web, "e", LevelNeutral),
			workload(web, "f", LevelUnknown),
		}, []ManagedHealthRollup{
			{Owners: web, Level: LevelUnhealthy, Checked: 6, NotHealthy: 3, NotGraded: 1, Progressing: 1, WithoutPods: 1,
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
