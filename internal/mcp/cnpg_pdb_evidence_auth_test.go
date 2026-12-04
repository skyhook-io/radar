package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// The MCP issues tool and get_cluster_overview drop CloudNativePG's expected primary
// budget only for a caller who can make each exact read behind it; anyone else
// gets the same warning as an unrecognised budget, in the list and the counts.
func TestCNPGPrimaryPDBFollowsTheCallersEvidence(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.ResetTestDynamicState)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	if err := k8s.NewCNPGPDBTestFixture(2).Install(""); err != nil {
		t.Fatal(err)
	}
	ns := k8s.CNPGPDBTestNamespace
	for _, deny := range []string{"", "nodes", "clusters", "pods"} {
		t.Run("deny="+deny, func(t *testing.T) {
			perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{ns}}
			perms.SetCanI("list", "postgresql.cnpg.io", "clusters", ns, deny != "clusters")
			perms.SetCanI("list", "", "pods", ns, deny != "pods")
			perms.SetCanI("list", "", "nodes", "", deny != "nodes")
			user := "db-reader-" + deny
			seedTestPermCache(user, nil, perms)
			t.Cleanup(getPermCache().Invalidate)
			ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: user})
			verified := deny == ""

			result, _, err := handleIssuesTool(ctx, nil, issuesInput{Namespace: ns, Kind: "PodDisruptionBudget"})
			if err != nil {
				t.Fatal(err)
			}
			var issuesResp issuesapi.Response
			if err := json.Unmarshal([]byte(extractText(t, result)), &issuesResp); err != nil {
				t.Fatal(err)
			}
			rows := map[string]issuesapi.Issue{}
			for _, i := range issuesResp.Issues {
				rows[i.Name] = i
			}
			got, shown := rows["pg-primary"]
			if _, ok := rows["plain"]; !ok || shown == verified || issuesResp.Total != len(rows) {
				t.Fatalf("issues tool rows=%+v total=%d verified=%v", rows, issuesResp.Total, verified)
			}
			if shown && (got.Message != rows["plain"].Message || got.Action != rows["plain"].Action || !got.FirstSeen.Equal(rows["plain"].FirstSeen)) {
				t.Fatalf("restricted caller can tell the budgets apart: %+v vs %+v", got, rows["plain"])
			}

			// The overview summarizes the same issues for the same caller.
			result, _, err = handleGetClusterOverview(ctx, nil, clusterOverviewInput{Namespace: ns})
			if err != nil {
				t.Fatal(err)
			}
			var overview clusterOverview
			if err := json.Unmarshal([]byte(extractText(t, result)), &overview); err != nil {
				t.Fatal(err)
			}
			if overview.Issues.Total != issuesResp.Total {
				t.Fatalf("overview counts %d issues, issues returned %d", overview.Issues.Total, issuesResp.Total)
			}
			for _, h := range overview.Issues.Top {
				if _, ok := rows[h.Name]; !ok {
					t.Fatalf("overview names %s, which issues did not return for this caller", h.Name)
				}
			}
		})
	}
}

func TestCNPGBlockingPDBCopyFollowsTheCallersEvidence(t *testing.T) {
	t.Cleanup(k8s.ResetTestState)
	t.Cleanup(k8s.ResetTestDynamicState)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	f := k8s.NewCNPGPDBTestFixture(2)
	f.Nodes["node-2"].Spec.Unschedulable = true
	if err := f.Install(""); err != nil {
		t.Fatal(err)
	}
	ns := k8s.CNPGPDBTestNamespace
	for _, deny := range []string{"", "nodes"} {
		t.Run("deny="+deny, func(t *testing.T) {
			perms := &pkgauth.UserPermissions{AllowedNamespaces: []string{ns}}
			perms.SetCanI("list", "postgresql.cnpg.io", "clusters", ns, true)
			perms.SetCanI("list", "", "pods", ns, true)
			perms.SetCanI("list", "", "nodes", "", deny != "nodes")
			user := "blocking-reader-" + deny
			seedTestPermCache(user, nil, perms)
			t.Cleanup(getPermCache().Invalidate)
			ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: user})
			result, _, err := handleIssuesTool(ctx, nil, issuesInput{Namespace: ns, Kind: "PodDisruptionBudget"})
			if err != nil {
				t.Fatal(err)
			}
			var resp issuesapi.Response
			if err := json.Unmarshal([]byte(extractText(t, result)), &resp); err != nil {
				t.Fatal(err)
			}
			rows := map[string]issuesapi.Issue{}
			for _, i := range resp.Issues {
				rows[i.Name] = i
			}
			got, plain := rows["pg-primary"], rows["plain"]
			if deny == "" && (!strings.HasPrefix(got.Message, "CloudNativePG manages this budget") || strings.Contains(got.Action, "Relax")) {
				t.Fatalf("verified caller got %q / %q", got.Message, got.Action)
			}
			if deny != "" && (got.Message != plain.Message || got.Action != plain.Action || !got.FirstSeen.Equal(plain.FirstSeen)) {
				t.Fatalf("restricted caller can tell the budgets apart: %+v vs %+v", got, plain)
			}
		})
	}
}
