package health

import (
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestGroupManagedHealth(t *testing.T) {
	web := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "shop", ReleaseName: "web"}}
	worker := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "shop", ReleaseName: "worker"}}
	ungraded := ManagedOwners{Helm: HelmOwner{ReleaseNamespace: "tools", ReleaseName: "web"}}
	marks := map[string]string{
		"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "base",
		"projectsveltos.io/cluster": "sveltos/team/east", "projectsveltos.io/deploymenttype": "Remote",
	}
	remote := ManagedOwners{Sveltos: sveltos.Owner{
		Profile:        resourceid.NewRef(sveltos.ConfigGroup, "ClusterProfile", "", "base"),
		Cluster:        resourceid.NewRef(sveltos.ClusterGroup, "SveltosCluster", "team", "east"),
		DeploymentType: "Remote",
	}}
	sveltosOnly := WorkloadOwners(marks)
	marks["meta.helm.sh/release-name"] = web.Helm.ReleaseName
	marks["meta.helm.sh/release-namespace"] = web.Helm.ReleaseNamespace
	both := ManagedOwners{Helm: web.Helm, Sveltos: remote.Sveltos}
	local := remote
	local.Sveltos.DeploymentType = "Local"
	west := remote
	west.Sveltos.Cluster.Name = "west"
	extra := remote
	extra.Sveltos.Profile.Name = "extra"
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
			{Owners: web, Level: LevelHealthy, Graded: 1},
			{Owners: worker, Level: LevelNeutral, Graded: 1},
			{Owners: ungraded, Level: LevelUnknown, NotGraded: 1},
		}},
		{"owner combinations", []ManagedWorkload{
			workload(extra, "agent", LevelHealthy), workload(west, "worker", LevelHealthy), workload(sveltosOnly, "api", LevelHealthy),
			workload(WorkloadOwners(marks), "web", LevelHealthy), workload(local, "index", LevelHealthy), workload(remote, "db", LevelHealthy),
			workload(web, "proxy", LevelHealthy),
		}, []ManagedHealthRollup{
			{Owners: web, Level: LevelHealthy, Graded: 1},
			{Owners: both, Level: LevelHealthy, Graded: 1},
			{Owners: local, Level: LevelHealthy, Graded: 1},
			{Owners: remote, Level: LevelHealthy, Graded: 2},
			{Owners: west, Level: LevelHealthy, Graded: 1},
			{Owners: extra, Level: LevelHealthy, Graded: 1},
		}},
		{"mixed grades and deterministic worst", []ManagedWorkload{
			workload(web, "z", LevelUnhealthy), workload(web, "b", LevelDegraded), workload(web, "a", LevelUnhealthy),
			{Owners: web, Ref: ref("c"), Grade: WorkloadGrade{Level: LevelNeutral, Progressing: true}, PodsNotRead: true}, workload(web, "d", LevelHealthy), workload(web, "e", LevelNeutral),
			workload(web, "f", LevelUnknown),
		}, []ManagedHealthRollup{
			{Owners: web, Level: LevelUnhealthy, Graded: 6, Impaired: 3, NotGraded: 1, Progressing: 1, PodsNotRead: 1,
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
