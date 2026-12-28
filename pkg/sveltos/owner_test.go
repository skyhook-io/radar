package sveltos

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func TestOwnerWithoutRegistrationJSON(t *testing.T) {
	owner := OwnerFromAnnotations(map[string]string{
		"projectsveltos.io/owner-kind": "Profile",
		"projectsveltos.io/owner-name": "base",
	})
	data, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"profile": map[string]any{
		"group": ConfigGroup, "kind": "Profile", "namespace": "", "name": "base",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("partial owner = %s, want %+v", data, want)
	}
}

func TestOwnerFromAnnotations(t *testing.T) {
	profile := resourceid.NewRef(ConfigGroup, "Profile", "", "base")
	for _, tc := range []struct {
		name, kind, owner, cluster, deploymentType string
		want                                       Owner
	}{
		{"remote", "ClusterProfile", "base", "sveltos/team/east", "Remote", Owner{
			Profile:        resourceid.NewRef("config.projectsveltos.io", "ClusterProfile", "", "base"),
			Cluster:        resourceid.NewRef("lib.projectsveltos.io", "SveltosCluster", "team", "east"),
			DeploymentType: "Remote",
		}},
		{"local", "Profile", "base", "capi/team/east", "Local", Owner{
			Profile:        resourceid.NewRef(ConfigGroup, "Profile", "team", "base"),
			Cluster:        resourceid.NewRef("cluster.x-k8s.io", "Cluster", "team", "east"),
			DeploymentType: "Local",
		}},
		{"no registration", "Profile", "base", "", "Remote", Owner{Profile: profile, DeploymentType: "Remote"}},
		{"no deployment type", "Profile", "base", "capi/team/east", "", Owner{
			Profile: resourceid.NewRef(ConfigGroup, "Profile", "team", "base"),
			Cluster: resourceid.NewRef("cluster.x-k8s.io", "Cluster", "team", "east"),
		}},
		{"unknown type", "Profile", "base", "other/team/east", "invalid", Owner{Profile: profile}},
		{"empty namespace", "Profile", "base", "sveltos//east", "Remote", Owner{Profile: profile, DeploymentType: "Remote"}},
		{"invalid namespace", "Profile", "base", "capi/Team/east", "Remote", Owner{Profile: profile, DeploymentType: "Remote"}},
		{"extra segment", "Profile", "base", "capi/team/east/more", "", Owner{Profile: profile}},
		{"retained resource", "", "", "sveltos/team/east", "Local", Owner{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := OwnerFromAnnotations(map[string]string{
				"projectsveltos.io/owner-kind": tc.kind, "projectsveltos.io/owner-name": tc.owner,
				"projectsveltos.io/cluster": tc.cluster, "projectsveltos.io/deploymenttype": tc.deploymentType,
			})
			if got != tc.want {
				t.Fatalf("owner = %+v, want %+v", got, tc.want)
			}
		})
	}
}
