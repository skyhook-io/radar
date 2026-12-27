package tree

import (
	"math"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestParseArgoManagedResourcesSyncWaveTypes(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{
			"resources": []any{
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "from-int64", "syncWave": int64(2)},
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "from-float64", "syncWave": float64(-1)},
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "from-string", "syncWave": "3"},
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "from-inf", "syncWave": math.Inf(1)},
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "from-nan", "syncWave": math.NaN()},
				map[string]any{"group": "apps", "kind": "Deployment", "namespace": "app", "name": "omitted"},
			},
		},
	}}
	got := parseArgoManagedResources(app)
	want := []string{"2", "-1", "3", "", "", ""}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Data["syncWave"] != w {
			t.Errorf("row %d (%s): syncWave = %q, want %q", i, got[i].Ref.Name, got[i].Data["syncWave"], w)
		}
	}
}

func TestParseFluxInventoryID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want ResourceRef
		ok   bool
	}{
		{
			name: "typical Deployment ID",
			id:   "flux-system_podinfo_apps_Deployment",
			want: ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "flux-system", Name: "podinfo"},
			ok:   true,
		},
		{
			name: "name with underscores rejoined correctly",
			id:   "ns_my_weird_name_apps_Deployment",
			want: ResourceRef{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "my_weird_name"},
			ok:   true,
		},
		{
			name: "core group string normalized to empty",
			id:   "default_my-cm_core_ConfigMap",
			want: ResourceRef{Group: "", Kind: "ConfigMap", Namespace: "default", Name: "my-cm"},
			ok:   true,
		},
		{
			name: "non-core group preserved",
			id:   "monitoring_alerts_monitoring.coreos.com_PrometheusRule",
			want: ResourceRef{Group: "monitoring.coreos.com", Kind: "PrometheusRule", Namespace: "monitoring", Name: "alerts"},
			ok:   true,
		},
		{
			name: "colon in an RBAC name, written as a double underscore",
			id:   "_system__metrics-server_rbac.authorization.k8s.io_ClusterRole",
			want: ResourceRef{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "system:metrics-server"},
			ok:   true,
		},
		{
			name: "fewer than 4 parts → invalid",
			id:   "only_three_parts",
			ok:   false,
		},
		{
			name: "exactly 4 parts (minimum valid)",
			id:   "ns_name_g_K",
			want: ResourceRef{Group: "g", Kind: "K", Namespace: "ns", Name: "name"},
			ok:   true,
		},
		{
			name: "empty string is invalid",
			id:   "",
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseFluxInventoryID(tc.id)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !tc.ok {
				return
			}
			if got != tc.want {
				t.Fatalf("ref = %+v, want %+v", got, tc.want)
			}
		})
	}
}
