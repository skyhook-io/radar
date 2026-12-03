package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestHTTPUpgradeAuthorizerDecisionMatrix(t *testing.T) {
	s := &Server{permCache: auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)}
	perms := &auth.UserPermissions{AllowedNamespaces: nil}
	perms.SetCanI("list", "", "nodes", "", true)
	perms.SetCanI("list", "", "persistentvolumes", "", false)
	perms.SetCanI("list", "storage.k8s.io", "csidrivers", "", true)
	perms.SetCanI("list", "admissionregistration.k8s.io", "validatingwebhookconfigurations", "", true)
	perms.SetCanI("list", "scheduling.k8s.io", "workloads", "team-a", true)
	perms.SetCanI("list", "", "secrets", "team-a", true)
	perms.SetCanI("list", "", "secrets", "team-b", false)
	s.seedUserPerms("upgrade-matrix", nil, perms)

	r := requestWithUser("GET", "/api/upgrade-readiness", &auth.User{Username: "upgrade-matrix"})
	authz := httpUpgradeAuthorizer{s: s, r: r}
	for _, tc := range []struct {
		group, resource, namespace     string
		wantAllowed, wantAuthoritative bool
	}{
		{"", "nodes", "", true, true},
		{"", "persistentvolumes", "", false, true},
		{"storage.k8s.io", "csidrivers", "", true, true},
		{"admissionregistration.k8s.io", "validatingwebhookconfigurations", "", true, true},
		{"scheduling.k8s.io", "workloads", "team-a", true, true},
		// Unseeded → SAR against a nil client → fail closed. Cluster-wide pod
		// visibility must not imply cluster-scoped reads.
		{"apiregistration.k8s.io", "apiservices", "", false, false},
	} {
		if got := authz.CanList(tc.group, tc.resource, tc.namespace); got.Allowed != tc.wantAllowed || got.Authoritative != tc.wantAuthoritative {
			t.Fatalf("CanList(%q,%q,%q) = %+v, want allowed=%v authoritative=%v", tc.group, tc.resource, tc.namespace, got, tc.wantAllowed, tc.wantAuthoritative)
		}
	}
	filtered, _ := authz.FilterNamespacesByCanList("", "secrets", []string{"team-a", "team-b"})
	if len(filtered) != 1 || filtered[0] != "team-a" {
		t.Fatalf("FilterNamespacesByCanList = %v, want [team-a]", filtered)
	}
	if decision := authz.CanGetSubresource("", "nodes", "proxy"); decision.Allowed || decision.Authoritative {
		t.Fatalf("authenticated nodes/proxy with no apiserver = %+v, want non-authoritative failure", decision)
	}
	noAuthReq := requestWithUser("GET", "/api/upgrade-readiness", nil)
	if decision := (httpUpgradeAuthorizer{s: s, r: noAuthReq}).CanGetSubresource("", "nodes", "proxy"); !decision.Allowed || !decision.Authoritative {
		t.Fatalf("auth-off subresource decision = %+v, want authoritative pass-through", decision)
	}
}

// Radar reads kubelets as itself in constrained mode, so the person's own
// SubjectAccessReview decides, and the ceiling (which grants no kubelet
// access) is not consulted.
func TestHTTPUpgradeAuthorizerPersonCanGetSubresource(t *testing.T) {
	setConstrainedImpersonation(t)
	var asked []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		attrs := review.Spec.ResourceAttributes
		if attrs == nil {
			t.Errorf("review without resource attributes: %+v", review)
			return
		}
		asked = append(asked, r.URL.Path+" "+attrs.Resource+"/"+attrs.Subresource)
		w.Header().Set("Content-Type", "application/json")
		allowed := attrs.Subresource == "metrics"
		_, _ = fmt.Fprintf(w, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":%v}}`, allowed)
	}))
	defer upstream.Close()
	cfg := &rest.Config{Host: upstream.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SnapshotTestConnection())
	conn := k8s.InstallTestConnection("kubelet-reads", cfg, client, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	r := requestWithUser("GET", "/api/upgrade-readiness", &auth.User{Username: "alice"})
	r = r.WithContext(k8s.WithConnection(r.Context(), conn))
	authz := httpUpgradeAuthorizer{s: &Server{}, r: r}
	if got := authz.PersonCanGetSubresource("", "nodes", "metrics"); !got.Allowed || !got.Authoritative {
		t.Fatalf("metrics = %+v (asked %v)", got, asked)
	}
	if got := authz.PersonCanGetSubresource("", "nodes", "configz"); got.Allowed || !got.Authoritative {
		t.Fatalf("configz = %+v, want an authoritative denial", got)
	}
	for _, a := range asked {
		if !strings.HasPrefix(a, "/apis/authorization.k8s.io/v1/subjectaccessreviews ") {
			t.Fatalf("asked %q, want only the person's SubjectAccessReview", a)
		}
	}
}
