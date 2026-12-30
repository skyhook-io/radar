package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

const (
	certificateTestPath       = "/apis/cert-manager.io/v1/namespaces/shop/certificates/web-tls"
	certificateTestActionBase = "/api/resource-actions/cert-manager.io/Certificate/renew"
)

type certificateStub struct {
	server *Server
	calls  *[]recordedK8sCall
	cert   map[string]any
	sar    []authv1.ResourceAttributes
}

// newCertificateStub serves one Certificate whose caller holds what
// cert-manager's edit role grants: update, not patch, on certificates/status.
func newCertificateStub(t *testing.T) *certificateStub {
	t.Helper()
	st := &certificateStub{cert: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"namespace": "shop", "name": "web-tls", "uid": "cert-uid-1", "resourceVersion": "10", "generation": int64(2)},
		"spec":     map[string]any{"secretName": "web-tls", "issuerRef": map[string]any{"name": "ca"}, "privateKey": map[string]any{"rotationPolicy": "Always"}},
		"status": map[string]any{
			"revision":   int64(3),
			"conditions": []any{map[string]any{"type": "Ready", "status": "True", "reason": "Ready"}},
		},
	}}
	resource := func(kind, name string) k8s.APIResource {
		return k8s.APIResource{Group: "cert-manager.io", Version: "v1", Kind: kind, Name: name, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch", "update"}}
	}
	resources := []k8s.APIResource{resource("Certificate", "certificates"), resource("Issuer", "issuers")}
	forbid := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
	}
	st.server, st.calls = setupInProcessK8sStubWithResources(t, resources, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
			var review authv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			attrs := *review.Spec.ResourceAttributes
			st.sar = append(st.sar, attrs)
			review.APIVersion, review.Kind = authv1.SchemeGroupVersion.String(), "SelfSubjectAccessReview"
			review.Status.Allowed = attrs.Verb == "get" || attrs.Verb == "update" && attrs.Subresource == "status"
			_ = json.NewEncoder(w).Encode(review)
		case r.Method == http.MethodGet && r.URL.Path == certificateTestPath:
			_ = json.NewEncoder(w).Encode(st.cert)
		case r.Method == http.MethodPut && r.URL.Path == certificateTestPath+"/status":
			var next map[string]any
			_ = json.NewDecoder(r.Body).Decode(&next)
			st.cert["status"] = next["status"]
			st.cert["metadata"].(map[string]any)["resourceVersion"] = "11"
			_ = json.NewEncoder(w).Encode(st.cert)
		default:
			forbid(w)
		}
	})
	st.server.listenAddress = DefaultListenAddress
	return st
}

func (st *certificateStub) writes() []recordedK8sCall {
	return slices.DeleteFunc(slices.Clone(*st.calls), func(c recordedK8sCall) bool {
		return c.Method == http.MethodGet || strings.Contains(c.Path, "selfsubjectaccessreviews")
	})
}

func certificateTarget() map[string]any {
	return map[string]any{"target": map[string]string{"namespace": "shop", "name": "web-tls"}}
}

func TestMountedCertificateRenew(t *testing.T) {
	st := newCertificateStub(t)

	rec := doD4Request(t, st.server.router, http.MethodPost, certificateTestActionBase+"/access", certificateTarget(), nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"access":"allowed"}` {
		t.Fatalf("access = (%d, %s), want 200 allowed", rec.Code, rec.Body.String())
	}
	if len(st.sar) != 2 || st.sar[0].Verb != "get" || st.sar[0].Subresource != "" || st.sar[1].Verb != "update" || st.sar[1].Subresource != "status" {
		t.Fatalf("access checks = %+v, want get certificates and update certificates/status", st.sar)
	}

	rec = doD4Request(t, st.server.router, http.MethodPost, certificateTestActionBase+"/preview", certificateTarget(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if len(prev.Warnings) != 1 || prev.Warnings[0].Code != "issuer_unchecked" {
		t.Fatalf("warnings = %+v, want issuer_unchecked for an issuer the caller can't read", prev.Warnings)
	}

	execute := pkgactions.ExecuteRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-tls"}, ExecutionID: "exec-renew", FromPreview: &prev.FromPreview,
	}
	rec = doD4Request(t, st.server.router, http.MethodPost, certificateTestActionBase+"/execute", execute, nil)
	var resp pkgactions.ExecuteResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != http.StatusOK || resp.Outcome != pkgactions.OutcomeApplied {
		t.Fatalf("execute = %d: %s", rec.Code, rec.Body.String())
	}
	writes := st.writes()
	if len(writes) != 1 || writes[0].Method != http.MethodPut || writes[0].Path != certificateTestPath+"/status" {
		t.Fatalf("writes = %+v, want one PUT of the status", writes)
	}
	var sent struct {
		Metadata struct{ UID, ResourceVersion string }
		Status   struct {
			Revision   int64
			Conditions []struct{ Type, Status, Reason string }
		}
	}
	if err := json.Unmarshal([]byte(writes[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	conds := sent.Status.Conditions
	if sent.Metadata.UID != "cert-uid-1" || sent.Metadata.ResourceVersion != "10" || sent.Status.Revision != 3 ||
		len(conds) != 2 || conds[0].Type != "Ready" || conds[1].Type != "Issuing" || conds[1].Status != "True" || conds[1].Reason != "ManuallyTriggered" {
		t.Fatalf("status write = %+v", sent)
	}

	// The same approval sent twice while cert-manager works asks for nothing more.
	execute.ExecutionID = "exec-renew-again"
	rec = doD4Request(t, st.server.router, http.MethodPost, certificateTestActionBase+"/execute", execute, nil)
	assertD4ErrorResponse(t, rec, http.StatusUnprocessableEntity, pkgactions.ErrCodeActionNotApplicable, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
	if n := len(st.writes()); n != 1 {
		t.Fatalf("writes after a repeated approval = %d, want 1", n)
	}
}

func TestCertificateRenewNeedsSignInWhenShared(t *testing.T) {
	alice := &auth.User{Username: "alice", Groups: []string{"devs"}}
	for _, tc := range []struct {
		name   string
		listen string
		mode   string
		user   *auth.User
		refuse bool
	}{
		{name: "local", listen: DefaultListenAddress},
		{name: "shared_without_sign_in", listen: AllInterfacesAddress, refuse: true},
		{name: "shared_with_sign_in", listen: AllInterfacesAddress, mode: "proxy", user: alice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newCertificateStub(t)
			st.server.listenAddress = tc.listen
			st.server.authConfig.Mode = tc.mode

			req := doD4Request(t, st.server.router, http.MethodGet, "/api/capabilities", nil, tc.user)
			var caps struct {
				ReviewedActions pkgactions.ReviewedActionsCapability `json:"reviewedActions"`
			}
			if err := json.Unmarshal(req.Body.Bytes(), &caps); err != nil {
				t.Fatalf("capabilities = %d: %s", req.Code, req.Body.String())
			}
			if offered := slices.Contains(caps.ReviewedActions.Actions, pkgactions.ActionCertificateRenew); offered == tc.refuse {
				t.Errorf("renew offered = %v", offered)
			}
			if !slices.Contains(caps.ReviewedActions.Actions, pkgactions.ActionDeploymentRestart) {
				t.Error("an action without the sign-in rule disappeared")
			}

			*st.calls = nil
			for _, stage := range []string{"access", "preview", "execute"} {
				rec := doD4Request(t, st.server.router, http.MethodPost, certificateTestActionBase+"/"+stage, certificateTarget(), tc.user)
				if !tc.refuse {
					if rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
						t.Errorf("%s = %d: %s", stage, rec.Code, rec.Body.String())
					}
					continue
				}
				e := assertD4ErrorResponse(t, rec, http.StatusForbidden, pkgactions.ErrCodeIdentityRequired, pkgactions.RetryNone, pkgactions.DispatchNotDispatched)
				if want := "This Radar has no sign-in, so it can't tell who is asking. Turn on sign-in to use this action."; e.Message != want {
					t.Errorf("%s message = %q", stage, e.Message)
				}
			}
			if tc.refuse && len(*st.calls) != 0 {
				t.Errorf("refused requests reached Kubernetes: %+v", *st.calls)
			}
		})
	}
}
