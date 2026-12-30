package cloud

import (
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestOwnerAccessKnowsEveryChartGrant(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/helm/radar/files/integration-write-baseline.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Capabilities map[string]any `json:"capabilities"`
	}
	if err := yaml.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	if want := slices.Sorted(maps.Keys(policy.Capabilities)); !slices.Equal(ownerAccessIDs, want) {
		t.Fatalf("Radar accepts %v; the chart can approve %v", ownerAccessIDs, want)
	}
}

func TestFilterOwnerAccess(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	t.Setenv("RADAR_CLOUD_OWNER_ACCESS", "argocd,sveltos,velero,velero-delete,unknown")
	for _, tc := range []struct {
		name   string
		tunnel bool
		role   string
		want   []string
	}{
		{"approved", true, "radar:owner", []string{"radar:owner", "radar:owner-access:argocd", "radar:owner-access:sveltos", "radar:owner-access:velero", "radar:idp:ops"}},
		{"legacy owner", true, "cloud:owner", []string{"cloud:owner", "radar:owner-access:argocd", "radar:owner-access:sveltos", "radar:owner-access:velero", "radar:idp:ops"}},
		{"member", true, "radar:member", []string{"radar:member", "radar:idp:ops"}},
		{"outside tunnel", false, "radar:owner", []string{"radar:owner", "radar:idp:ops"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groups := []string{tc.role, "radar:owner-access:argocd", "radar:owner-access:sveltos", "radar:owner-access:velero",
				"radar:owner-access:velero-download", "radar:owner-access:velero-delete", "radar:owner-access:unknown", "radar:idp:ops"}
			if got := FilterOwnerAccess(groups, tc.tunnel); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("groups = %v; want %v", got, tc.want)
			}
		})
	}
	if got := OwnerAccess(); !slices.Equal(got, []string{"argocd", "sveltos", "velero"}) {
		t.Fatalf("approved grants = %v", got)
	}
}

func TestFilterOwnerAccessAdmitsVeleroBackupDataOnlyWhenApproved(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	t.Setenv("RADAR_CLOUD_OWNER_ACCESS", "velero,velero-download")
	groups := []string{"radar:owner", "radar:owner-access:velero", "radar:owner-access:velero-download"}
	if got := FilterOwnerAccess(groups, true); !slices.Equal(got, groups) {
		t.Fatalf("groups = %v; want %v", got, groups)
	}
}
