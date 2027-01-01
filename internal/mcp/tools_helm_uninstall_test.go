package mcp

import (
	"errors"
	"net/http"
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

// wantCaller fails t if Radar reads a release or deletes anything as itself.
func wantCaller(t *testing.T, api *helmtest.API) {
	api.OnRequest = func(r *http.Request) {
		if got := r.Header.Get("Impersonate-User"); got != helmtest.User {
			t.Errorf("%s %s as %q, want the caller", r.Method, r.URL.Path, got)
		}
	}
}

func TestManageHelmUninstallWithADeniedResource(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.ConfigMap("flags")+helmtest.Route("web"))
	wantCaller(t, api)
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

func TestManageHelmTellsNothingAboutAnUnreadableRelease(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("private-settings")+helmtest.Route("private-web"))
	api.DenySecrets = true
	api.Deny["httproutes"] = true
	wantCaller(t, api)
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)
	ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: helmtest.User})
	result, _, err := handleManageHelm(ctx, nil, manageHelmInput{Action: "uninstall", Namespace: helmtest.Namespace, Name: helmtest.Release})
	if err == nil || strings.Contains(err.Error(), "private-") {
		t.Errorf("result %v, error %v", result, err)
	}
}

func TestUninstallIncompleteForAgentWhenNothingIsConfirmed(t *testing.T) {
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "a", errors.New("no"))
	for _, tt := range []struct {
		failure error
		want    string
	}{
		{refused, "Every deletion was refused"},
		{errors.New("connection reset"), "No deletion was confirmed, so check which resources are left"},
	} {
		incomplete := &helm.UninstallIncompleteError{Requested: 1, Failures: []error{tt.failure}}
		if got := uninstallIncompleteForAgent(incomplete, incomplete).Error(); !strings.Contains(got, tt.want) {
			t.Errorf("missing %q in %q", tt.want, got)
		}
	}
}
