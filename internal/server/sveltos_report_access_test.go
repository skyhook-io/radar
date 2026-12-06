package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

var sveltosClusterReportGVR = schema.GroupVersionResource{Group: "config.projectsveltos.io", Version: "v1beta1", Resource: "clusterreports"}

const (
	sveltosSecretValue    = "c3VwZXItc2VjcmV0"
	sveltosConfigMapValue = "replicas-from-60"
)

func setupSveltosClusterReport(t *testing.T) {
	t.Helper()
	addPackageNamespaces(t, "fleet")
	gvr := sveltosClusterReportGVR
	u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"resourceReports": []any{
		map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
			"message": "--- deployed\n+++ proposed\n-  token: " + sveltosSecretValue + "\n"},
		map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
			"message": "--- deployed\n+++ proposed\n-  cpu: " + sveltosConfigMapValue + "\n"},
	}}}}
	u.SetAPIVersion("config.projectsveltos.io/v1beta1")
	u.SetKind("ClusterReport")
	u.SetNamespace("fleet")
	u.SetName("team-quotas--sveltos--spoke-a")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvr: "ClusterReportList",
		{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
	}, u)
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{
		Group: gvr.Group, Version: gvr.Version, Kind: "ClusterReport", Name: gvr.Resource,
		Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
	}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	if err := dc.EnsureWatching(gvr); err != nil {
		t.Fatal(err)
	}
	if !dc.WaitForSync(gvr, 5*time.Second) {
		t.Fatal("ClusterReport cache did not sync")
	}
}

// A dry-run plan is readable by whoever can read the same namespace's
// ClusterSummaries, with the Secret diff withheld; a direct clusterreports
// grant neither suffices nor is needed.
func TestProxyAuth_SveltosClusterReportsFollowSummaryRBAC(t *testing.T) {
	setupSveltosClusterReport(t)
	for _, tt := range []struct {
		name               string
		summaries, reports bool
	}{
		{"summary reader without report RBAC", true, false},
		{"report RBAC without summary access", false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := newAuthTestServer(t)
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
			for _, ns := range []string{"", "fleet"} {
				for _, verb := range []string{"list", "get"} {
					perms.SetCanI(verb, "config.projectsveltos.io", "clustersummaries", ns, tt.summaries)
					perms.SetCanI(verb, "config.projectsveltos.io", "clusterreports", ns, tt.reports)
				}
			}
			env.srv.seedUserPerms("viewer", nil, perms)

			for _, path := range []string{
				"/api/resources/clusterreports?group=config.projectsveltos.io&namespaces=fleet",
				"/api/resources/clusterreports/fleet/team-quotas--sveltos--spoke-a?group=config.projectsveltos.io",
			} {
				resp := env.authGet(t, path, "viewer", "")
				body := readBody(t, resp)
				if strings.Contains(body, sveltosSecretValue) {
					t.Fatalf("%s: response carries the Secret diff: %s", path, body)
				}
				if tt.summaries {
					if resp.StatusCode != http.StatusOK || !strings.Contains(body, sveltosConfigMapValue) || !strings.Contains(body, k8score.SveltosSecretDiffWithheld) {
						t.Errorf("%s: status %d body %s, want the redacted plan", path, resp.StatusCode, body)
					}
				} else if resp.StatusCode != http.StatusForbidden || strings.Contains(body, sveltosConfigMapValue) {
					t.Errorf("%s: status %d body %s, want 403 without the plan", path, resp.StatusCode, body)
				}
			}
		})
	}
}
