package mcp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/release"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/helm/helmtest"
)

func TestManageHelmUninstallWithADeniedResource(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.ConfigMap("flags")+helmtest.Route("web"))
	api.Deny["httproutes"] = true
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)
	ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: helmtest.User})
	in := manageHelmInput{Action: "uninstall", Namespace: helmtest.Namespace, Name: helmtest.Release}

	result, _, err := handleManageHelm(ctx, nil, in)
	if err != nil {
		t.Fatal(err)
	}
	preview := decodeToolResult(t, result)
	message := preview["message"].(string)
	if preview["cannotDeleteCount"] != float64(1) || preview["cannotDelete"].([]any)[0].(map[string]any)["name"] != "web" || !strings.HasPrefix(message, "WARNING: this caller may not delete 1 of the 3 resources") {
		t.Fatalf("the preview must lead with the denied resource: %v", preview)
	}
	if len(api.Deleted()) != 0 {
		t.Fatalf("the preview deleted %v", api.Deleted())
	}

	in.Confirm = preview["confirm"].(string)
	_, _, err = handleManageHelm(ctx, nil, in)
	if err == nil {
		t.Fatal("want an error")
	}
	t.Log(err)
	for _, want := range []string{
		"Helm uninstall failed: Helm couldn't delete 1 of the 3 resources it tried",
		`User "helm-reviewer" cannot delete resource "httproutes"`,
		"The other 2 are deleted or being deleted",
		"history are still stored",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "source errors") {
		t.Errorf("chart source advice can't apply to an uninstall: %v", err)
	}
	if got := api.Deleted(); !slices.Equal(got, []string{"configmaps/flags", "configmaps/settings"}) {
		t.Errorf("deleted %v", got)
	}
	if rel := api.Stored(); rel == nil || rel.Info.Status != release.StatusUninstalling {
		t.Errorf("stored release: %+v", rel)
	}
	// The error says this tool won't retry; keep it true.
	if _, _, err := handleManageHelm(ctx, nil, manageHelmInput{Action: "uninstall", Namespace: helmtest.Namespace, Name: helmtest.Release}); err == nil || !strings.Contains(err.Error(), "release is uninstalling") {
		t.Errorf("retry: %v", err)
	}
}

func TestUninstallAccessSummary(t *testing.T) {
	refs := func(names ...string) []helm.ResourceRef {
		out := []helm.ResourceRef{}
		for _, name := range names {
			out = append(out, helm.ResourceRef{Kind: "ConfigMap", Name: name})
		}
		return out
	}
	for _, tt := range []struct {
		name    string
		preview helm.MCPUninstallPreview
		want    []string
		not     string
	}{
		{"nothing to delete", helm.MCPUninstallPreview{}, nil, "permission"},
		{"nothing missing", helm.MCPUninstallPreview{Delete: refs("a")}, []string{"No missing delete permission", "weren't checked"}, "WARNING"},
		{"unchecked", helm.MCPUninstallPreview{Delete: refs("a", "b"), Unchecked: refs("b")}, []string{"1 of the 2 resources couldn't be checked"}, "No missing"},
		{"unreadable documents", helm.MCPUninstallPreview{Delete: refs("a"), ParseErrors: 2}, []string{"2 documents in the release's manifest couldn't be read"}, "No missing"},
		{"denied and unchecked", helm.MCPUninstallPreview{Delete: refs("a", "b"), CannotDelete: refs("a"), Unchecked: refs("b")}, []string{"still try to delete the others", "1 of the 2 resources couldn't be checked"}, "would delete"},
		{"everything denied", helm.MCPUninstallPreview{Delete: refs("a"), CannotDelete: refs("a")}, []string{"may not delete 1 of the 1"}, "try to delete the others"},
		{"unknown kind deletes nothing", helm.MCPUninstallPreview{Delete: refs("a", "b"), UnknownKind: refs("a"), CannotDelete: refs("b")}, []string{"fails without deleting any resource", "can't finish"}, "try to delete the others"},
	} {
		got := uninstallAccessSummary(&tt.preview)
		for _, want := range tt.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q in %q", tt.name, want, got)
			}
		}
		if strings.Contains(got, tt.not) {
			t.Errorf("%s: unexpected %q in %q", tt.name, tt.not, got)
		}
	}
}

func TestUninstallIncompleteForAgentWhenNothingIsConfirmed(t *testing.T) {
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "a", errors.New("no"))
	for _, tt := range []struct {
		failure error
		want    string
	}{
		{refused, "Kubernetes refused every deletion"},
		{errors.New("connection reset"), "No deletion was confirmed, so check which resources are left"},
	} {
		incomplete := &helm.UninstallIncompleteError{Requested: 1, Failures: []error{tt.failure}}
		if got := uninstallIncompleteForAgent(incomplete, incomplete).Error(); !strings.Contains(got, tt.want) {
			t.Errorf("missing %q in %q", tt.want, got)
		}
	}
}
