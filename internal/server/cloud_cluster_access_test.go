package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
)

func TestCloudClusterAccessRequiresTunneledOwner(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		tunnel     bool
		user       *auth.User
		want       int
	}{
		{"local", "false", true, &auth.User{Username: "owner", Groups: []string{"radar:owner"}}, http.StatusNotFound},
		{"direct listener", "true", false, &auth.User{Username: "owner", Groups: []string{"radar:owner"}}, http.StatusNotFound},
		{"system", "true", true, &auth.User{Username: "system", System: true, Groups: []string{"radar:owner"}}, http.StatusForbidden},
		{"member", "true", true, &auth.User{Username: "member", Groups: []string{"radar:member"}}, http.StatusForbidden},
		{"token caller with only Kubernetes role", "true", true, &auth.User{Username: "member", Groups: []string{"radar:owner"}, HubGroups: []string{"radar:member"}}, http.StatusForbidden},
		{"owner", "true", true, &auth.User{Username: "owner", Groups: []string{"radar:owner"}}, http.StatusOK},
		{"token owner", "true", true, &auth.User{Username: "owner", Groups: []string{"developers"}, HubGroups: []string{"radar:owner"}}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RADAR_CLOUD_MODE", tc.mode)
			req := httptest.NewRequest(http.MethodGet, "/api/cloud/cluster-access", nil)
			req = req.WithContext(auth.ContextWithUser(req.Context(), tc.user))
			var handler http.Handler = http.HandlerFunc((&Server{}).handleCloudClusterAccess)
			if tc.tunnel {
				handler = cloud.AuthenticatedTunnelHandler(handler)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d cache=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
			}
		})
	}
}

func TestCloudClusterAccessReportsConfigWithoutCheckingSecrets(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateDisconnected}))
	oldNamespaces := k8s.RBACNamespaces()
	oldScope, oldExec := k8s.ForceNamespaceScope, k8s.ForceDisableExec
	k8s.SetRBACNamespaces([]string{"checkout", "payments"})
	k8s.ForceNamespaceScope, k8s.ForceDisableExec = false, true
	t.Cleanup(func() {
		k8s.SetRBACNamespaces(oldNamespaces)
		k8s.ForceNamespaceScope, k8s.ForceDisableExec = oldScope, oldExec
	})

	req := httptest.NewRequest(http.MethodGet, "/api/cloud/cluster-access", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "owner", Groups: []string{"radar:owner"}}))
	handler := cloud.AuthenticatedTunnelHandler(http.HandlerFunc((&Server{}).handleCloudClusterAccess))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var report cloudClusterAccess
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &report) != nil ||
		!report.ExecDisabled || !reflect.DeepEqual(report.ConfiguredNamespaces, []string{"checkout", "payments"}) ||
		report.AgentSecretReads != nil {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	req.URL.RawQuery = "checkSecrets=true"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestClusterAccessSecretChecksOnlyReviewAgentPermissions(t *testing.T) {
	client := fake.NewClientset()
	client.PrependReactor("create", "selfsubjectaccessreviews", func(action ktesting.Action) (bool, runtime.Object, error) {
		request := action.(ktesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		attrs := request.Spec.ResourceAttributes
		if attrs.Resource != "secrets" || attrs.Group != "" || attrs.Namespace != "" || attrs.Name != "" {
			t.Errorf("unexpected access review: %+v", attrs)
		}
		switch attrs.Verb {
		case "list":
			request.Status.Allowed = true
		case "get":
			request.Status.Denied = true
			request.Status.EvaluationError = "unrelated authorizer unavailable"
		case "watch":
			return true, nil, errors.New("authorizer unavailable")
		default:
			t.Errorf("unexpected verb %q", attrs.Verb)
		}
		return true, request, nil
	})
	reads := checkAgentSecretReads(context.Background(), client)
	if reads.List == nil || !*reads.List || reads.Get == nil || *reads.Get || reads.Watch != nil {
		t.Fatalf("unexpected results: %+v", reads)
	}
	if len(client.Actions()) != 3 {
		t.Fatalf("expected exactly three authorization checks, got %v", client.Actions())
	}
}

func TestCloudClusterAccessSecretReviewsUseConnectionCredential(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" ||
			r.Header.Get("Authorization") != "Bearer agent-test-token" || r.Header.Get("Impersonate-User") != "" ||
			len(r.Header.Values("Impersonate-Group")) != 0 {
			t.Errorf("unexpected review method, path, or credential: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":true}}`))
	}))
	defer upstream.Close()
	cfg := &rest.Config{Host: upstream.URL, BearerToken: "agent-test-token"}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	k8s.ResetTestDynamicState()
	t.Cleanup(k8s.ResetTestDynamicState)
	conn := k8s.InstallTestConnection("cluster-access-check", cfg, client, nil)
	t.Cleanup(k8s.SetTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected}))
	for _, user := range []*auth.User{
		{Username: "owner", Groups: []string{"radar:owner"}},
		{Username: "token-owner", Groups: []string{"developers"}, HubGroups: []string{"radar:owner"}, Token: "personal-test-token"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/cloud/cluster-access?checkSecrets=true", nil)
		req = req.WithContext(k8s.WithConnection(auth.ContextWithUser(req.Context(), user), conn))
		rec := httptest.NewRecorder()
		cloud.AuthenticatedTunnelHandler(http.HandlerFunc((&Server{}).handleCloudClusterAccess)).ServeHTTP(rec, req)
		var report cloudClusterAccess
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &report) != nil ||
			report.AgentSecretReads == nil || report.AgentSecretReads.List == nil || !*report.AgentSecretReads.List {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
}
