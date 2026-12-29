package resourceactions

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

var certificateRenewNow = time.Date(2026, 6, 1, 12, 0, 0, 500_000_000, time.UTC)

func certificateForRenewTest(mutate func(spec, status map[string]any)) *unstructured.Unstructured {
	spec := map[string]any{
		"secretName": "web-tls",
		"dnsNames":   []any{"web.example.com"},
		"issuerRef":  map[string]any{"name": "ca"},
		"privateKey": map[string]any{"rotationPolicy": "Always"},
	}
	status := map[string]any{
		"revision":    int64(4),
		"renewalTime": "2026-07-01T00:00:00Z",
		"conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "reason": "Ready", "message": "Certificate is up to date", "observedGeneration": int64(2)},
			map[string]any{"type": "example.com/Audited", "status": "Unknown"},
		},
	}
	if mutate != nil {
		mutate(spec, status)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "Certificate",
		"metadata": map[string]any{
			"namespace": "shop", "name": "web-tls", "uid": "uid-cert-1", "resourceVersion": "40", "generation": int64(2),
		},
		"spec":   spec,
		"status": status,
	}}
}

func issuerForRenewTest(kind, namespace, name, ready string, acmeServer any) *unstructured.Unstructured {
	spec := map[string]any{"ca": map[string]any{"secretName": "ca"}}
	if acmeServer != nil {
		spec = map[string]any{"acme": map[string]any{"server": acmeServer}}
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	}}
	u.SetNamespace(namespace)
	if ready != "" {
		u.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": ready}}}
	}
	return u
}

func certificateRenewCall(objs ...runtime.Object) (ActionCall, *clienttesting.Fake) {
	resources := map[string]string{"Certificate": "certificates", "Issuer": "issuers", "ClusterIssuer": "clusterissuers"}
	lists := map[schema.GroupVersionResource]string{}
	for kind, resource := range resources {
		lists[schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: resource}] = kind + "List"
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
	return ActionCall{
		Client: client,
		ResolveGVR: func(group, kind, _ string) (schema.GroupVersionResource, bool) {
			resource, ok := resources[kind]
			return schema.GroupVersionResource{Group: group, Version: "v1", Resource: resource}, ok && group == "cert-manager.io"
		},
		Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"devs"}},
		Now:    certificateRenewNow,
	}, &client.Fake
}

func previewCertificateRenew(t *testing.T, call ActionCall) (*pkgactions.PreviewResponse, *Error) {
	t.Helper()
	def, ok := DefaultEngine().Lookup(pkgactions.ActionCertificateRenew)
	if !ok {
		t.Fatal("missing renew action")
	}
	return DefaultEngine().Preview(context.Background(), def, call, pkgactions.PreviewRequest{
		Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-tls"},
	})
}

func executeCertificateRenew(t *testing.T, call ActionCall, prev *pkgactions.PreviewResponse) (*pkgactions.ExecuteResponse, *Error) {
	t.Helper()
	def, _ := DefaultEngine().Lookup(pkgactions.ActionCertificateRenew)
	resp, _, _, err := DefaultEngine().Execute(context.Background(), def, call, pkgactions.ExecuteRequest{
		Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web-tls"},
		ExecutionID: "exec-renew-1",
		FromPreview: &prev.FromPreview,
	})
	return resp, err
}

func certificateStatusUpdates(fake *clienttesting.Fake) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, a := range fake.Actions() {
		if verb := a.GetVerb(); verb == "get" || verb == "list" {
			continue
		}
		update, ok := a.(clienttesting.UpdateAction)
		if !ok || a.GetSubresource() != "status" || a.GetResource().Resource != "certificates" {
			panic("unexpected write: " + a.GetVerb() + " " + a.GetResource().Resource + "/" + a.GetSubresource())
		}
		out = append(out, update.GetObject().(*unstructured.Unstructured))
	}
	return out
}

func TestCertificateRenewKeepsOtherStatus(t *testing.T) {
	issuing := func(since string) map[string]any {
		return map[string]any{
			"type": "Issuing", "status": "True", "reason": "ManuallyTriggered",
			"message":            "Certificate re-issuance manually triggered",
			"observedGeneration": int64(2), "lastTransitionTime": since,
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(spec, status map[string]any)
		before string
		since  string
		at     int
	}{
		{name: "no_issuing_condition", before: "no Issuing condition", since: "2026-06-01T12:00:00Z", at: 2},
		{
			name: "after_a_failed_attempt",
			mutate: func(_, status map[string]any) {
				status["failedIssuanceAttempts"] = int64(3)
				status["lastFailureTime"] = "2026-06-01T09:00:00Z"
				status["conditions"] = append([]any{map[string]any{"type": "Issuing", "status": "False", "reason": "Failed", "message": "no", "lastTransitionTime": "2026-06-01T09:00:00Z"}}, status["conditions"].([]any)...)
			},
			before: "Issuing=False", since: "2026-06-01T12:00:00Z", at: 0,
		},
		{
			name: "failure_in_the_same_second",
			mutate: func(_, status map[string]any) {
				status["lastFailureTime"] = "2026-06-01T12:00:00Z"
			},
			before: "no Issuing condition", since: "2026-06-01T12:00:01Z", at: 2,
		},
		{
			name: "failure_ahead_of_radars_clock",
			mutate: func(_, status map[string]any) {
				status["lastFailureTime"] = "2026-06-01T12:03:00Z"
			},
			before: "no Issuing condition", since: "2026-06-01T12:03:01Z", at: 2,
		},
		{
			name:   "no_conditions",
			mutate: func(_, status map[string]any) { status["conditions"] = nil },
			before: "no Issuing condition", since: "2026-06-01T12:00:00Z", at: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cert := certificateForRenewTest(tc.mutate)
			call, fake := certificateRenewCall(cert.DeepCopy(), issuerForRenewTest("Issuer", "shop", "ca", "True", nil))
			prev, err := previewCertificateRenew(t, call)
			if err != nil {
				t.Fatal(err)
			}
			if want := []pkgactions.Delta{{Path: "/status/conditions", Before: tc.before, After: "Issuing=True"}}; !reflect.DeepEqual(prev.Changes[0].Deltas, want) {
				t.Fatalf("deltas = %+v, want %+v", prev.Changes[0].Deltas, want)
			}
			if want := "Ask cert-manager to issue a new certificate for Certificate shop/web-tls now. cert-manager replaces the certificate in Secret web-tls when the new one is issued."; prev.Summary != want {
				t.Fatalf("summary = %q", prev.Summary)
			}
			if len(prev.Warnings) != 0 {
				t.Fatalf("warnings = %+v, want none for a ready private CA", prev.Warnings)
			}
			fake.ClearActions()
			resp, err := executeCertificateRenew(t, call, prev)
			if err != nil || resp.Outcome != pkgactions.OutcomeApplied || len(resp.Effects) != 1 {
				t.Fatalf("execute = %+v, %v", resp, err)
			}

			for _, a := range fake.Actions() {
				if a.GetVerb() == "list" || a.GetResource().Resource != "certificates" {
					t.Fatalf("execute repeats a read made only for warnings: %s %s", a.GetVerb(), a.GetResource().Resource)
				}
			}

			want := cert.DeepCopy()
			conds, _, _ := unstructured.NestedSlice(want.Object, "status", "conditions")
			if tc.at < len(conds) {
				conds[tc.at] = issuing(tc.since)
			} else {
				conds = append(conds, issuing(tc.since))
			}
			_ = unstructured.SetNestedSlice(want.Object, conds, "status", "conditions")
			writes := certificateStatusUpdates(fake)
			if len(writes) != 1 || !reflect.DeepEqual(writes[0].Object, want.Object) {
				t.Fatalf("status writes = %+v\nwant one of %+v", writes, want.Object)
			}
		})
	}
}

func TestCertificateRenewRefusals(t *testing.T) {
	setIssuing := func(status map[string]any, value string) {
		status["conditions"] = append(status["conditions"].([]any), map[string]any{"type": "Issuing", "status": value})
	}
	for _, tc := range []struct {
		name   string
		mutate func(cert *unstructured.Unstructured)
		want   string
	}{
		{
			name: "already_issuing",
			mutate: func(c *unstructured.Unstructured) {
				setIssuing(c.Object["status"].(map[string]any), "True")
			},
			want: "cert-manager is already issuing a certificate for Certificate shop/web-tls; a renewal does nothing until that attempt ends",
		},
		{
			name: "terminating",
			mutate: func(c *unstructured.Unstructured) {
				now := metav1.NewTime(certificateRenewNow)
				c.SetDeletionTimestamp(&now)
				c.SetFinalizers([]string{"example.com/hold"})
			},
			want: "Certificate shop/web-tls is terminating",
		},
		{
			name:   "conditions_not_a_list",
			mutate: func(c *unstructured.Unstructured) { c.Object["status"].(map[string]any)["conditions"] = "Ready" },
			want:   "Certificate shop/web-tls has an unreadable /status/conditions field",
		},
		{
			name:   "condition_not_an_object",
			mutate: func(c *unstructured.Unstructured) { c.Object["status"].(map[string]any)["conditions"] = []any{"Ready"} },
			want:   "Certificate shop/web-tls has an unreadable /status/conditions field",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cert := certificateForRenewTest(nil)
			call, _ := certificateRenewCall(cert.DeepCopy())
			prev, err := previewCertificateRenew(t, call)
			if err != nil {
				t.Fatal(err)
			}

			tc.mutate(cert)
			call, fake := certificateRenewCall(cert)
			_, previewErr := previewCertificateRenew(t, call)
			_, executeErr := executeCertificateRenew(t, call, prev)
			for stage, err := range map[string]*Error{"preview": previewErr, "execute": executeErr} {
				if err == nil || err.Status != http.StatusUnprocessableEntity || err.Code != pkgactions.ErrCodeActionNotApplicable || err.Dispatch != pkgactions.DispatchNotDispatched || err.Message != tc.want {
					t.Errorf("%s = %+v, want 422 %q", stage, err, tc.want)
				}
			}
			if n := len(certificateStatusUpdates(fake)); n != 0 {
				t.Fatalf("refused renewal wrote %d times", n)
			}
		})
	}
}

func TestCertificateRenewDigest(t *testing.T) {
	digest := func(cert *unstructured.Unstructured) string {
		t.Helper()
		call, _ := certificateRenewCall(cert)
		prev, err := previewCertificateRenew(t, call)
		if err != nil {
			t.Fatal(err)
		}
		return prev.FromPreview.Digest
	}
	base := digest(certificateForRenewTest(nil))

	for name, mutate := range map[string]func(*unstructured.Unstructured){
		"edited_spec":      func(c *unstructured.Unstructured) { c.SetGeneration(3) },
		"finished_renewal": func(c *unstructured.Unstructured) { c.Object["status"].(map[string]any)["revision"] = int64(5) },
		"new_failure": func(c *unstructured.Unstructured) {
			c.Object["status"].(map[string]any)["failedIssuanceAttempts"] = int64(1)
		},
	} {
		cert := certificateForRenewTest(nil)
		mutate(cert)
		if digest(cert) == base {
			t.Errorf("%s keeps the approval valid", name)
		}
	}

	unrelated := certificateForRenewTest(nil)
	unrelated.SetResourceVersion("99")
	unrelated.SetLabels(map[string]string{"team": "web"})
	unrelated.Object["status"].(map[string]any)["renewalTime"] = "2026-07-02T00:00:00Z"
	if digest(unrelated) != base {
		t.Error("an unrelated change invalidates the approval")
	}
}

func TestCertificateRenewConflict(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Group: "cert-manager.io", Resource: "certificates"}, "web-tls", errors.New("changed"))
	for _, tc := range []struct {
		name       string
		change     func(cert *unstructured.Unstructured)
		wantCode   pkgactions.ErrorCode
		wantWrites int
	}{
		{
			name: "unrelated_write_is_kept",
			change: func(c *unstructured.Unstructured) {
				c.SetResourceVersion("41")
				c.Object["status"].(map[string]any)["renewalTime"] = "2026-08-01T00:00:00Z"
			},
			wantWrites: 2,
		},
		{
			name: "cert_manager_started_first",
			change: func(c *unstructured.Unstructured) {
				c.SetResourceVersion("41")
				status := c.Object["status"].(map[string]any)
				status["conditions"] = append(status["conditions"].([]any), map[string]any{"type": "Issuing", "status": "True"})
			},
			wantCode: pkgactions.ErrCodeActionNotApplicable, wantWrites: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, fake := certificateRenewCall(certificateForRenewTest(nil))
			prev, err := previewCertificateRenew(t, call)
			if err != nil {
				t.Fatal(err)
			}
			raced := false
			client := call.Client.(*dynamicfake.FakeDynamicClient)
			fake.PrependReactor("update", "certificates", func(a clienttesting.Action) (bool, runtime.Object, error) {
				if raced {
					return false, nil, nil
				}
				raced = true
				live := certificateForRenewTest(nil)
				tc.change(live)
				if err := client.Tracker().Update(a.GetResource(), live, "shop"); err != nil {
					t.Fatal(err)
				}
				return true, nil, conflict
			})
			resp, execErr := executeCertificateRenew(t, call, prev)
			writes := certificateStatusUpdates(fake)
			if len(writes) != tc.wantWrites {
				t.Fatalf("writes = %d, want %d (%v)", len(writes), tc.wantWrites, execErr)
			}
			if tc.wantCode != "" {
				if execErr == nil || execErr.Code != tc.wantCode {
					t.Fatalf("execute = %+v, want %s", execErr, tc.wantCode)
				}
				return
			}
			if execErr != nil || resp.Outcome != pkgactions.OutcomeApplied {
				t.Fatalf("execute = %+v, %v", resp, execErr)
			}
			if got, _, _ := unstructured.NestedString(writes[1].Object, "status", "renewalTime"); got != "2026-08-01T00:00:00Z" || writes[1].GetResourceVersion() != "41" {
				t.Fatalf("retry wrote renewalTime %q at resourceVersion %s", got, writes[1].GetResourceVersion())
			}
		})
	}
}

func TestCertificateRenewConfirmsStored(t *testing.T) {
	call, fake := certificateRenewCall(certificateForRenewTest(nil))
	prev, err := previewCertificateRenew(t, call)
	if err != nil {
		t.Fatal(err)
	}
	fake.PrependReactor("update", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, certificateForRenewTest(nil), nil
	})
	if _, err := executeCertificateRenew(t, call, prev); err == nil || err.Code != pkgactions.ErrCodeDispatchUnknown || err.Dispatch != pkgactions.DispatchUnknown {
		t.Fatalf("execute = %+v, want dispatch_unknown when the reply lacks Issuing=True", err)
	}
}

func TestCertificateRenewWarnings(t *testing.T) {
	const (
		limits     = "Public certificate authorities limit how often they issue for the same names."
		leLimits   = " Let's Encrypt allows 5 certificates for the same set of names in 7 days and 5 failed checks per name and account in an hour."
		cantCancel = "and Radar can't cancel a requested renewal."
	)
	clusterIssuer := func(spec, _ map[string]any) {
		spec["issuerRef"] = map[string]any{"name": "le", "kind": "ClusterIssuer", "group": "cert-manager.io"}
	}
	failedWith := func(message string) func(spec, status map[string]any) {
		return func(spec, status map[string]any) {
			clusterIssuer(spec, status)
			status["conditions"] = []any{map[string]any{"type": "Issuing", "status": "False", "reason": "Failed", "message": message}}
		}
	}
	notReady := func(reason string) func(spec, status map[string]any) {
		return func(_, status map[string]any) {
			status["conditions"] = []any{map[string]any{"type": "Ready", "status": "False", "reason": reason}}
		}
	}
	otherCertificate := func(namespace, name, secret string) *unstructured.Unstructured {
		other := certificateForRenewTest(func(spec, _ map[string]any) { spec["secretName"] = secret })
		other.SetNamespace(namespace)
		other.SetName(name)
		return other
	}
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: "cert-manager.io", Resource: "issuers"}, "ca", errors.New("no"))
	for _, tc := range []struct {
		name      string
		mutate    func(spec, status map[string]any)
		issuer    *unstructured.Unstructured
		issuerErr error
		others    []runtime.Object
		listErr   error
		want      []string
	}{
		{name: "private_ca", issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil)},
		{
			name: "lets_encrypt_production", mutate: clusterIssuer,
			issuer: issuerForRenewTest("ClusterIssuer", "", "le", "True", "https://acme-v02.api.letsencrypt.org/directory"),
			want:   []string{"issuer_rate_limits: ClusterIssuer le uses the ACME server acme-v02.api.letsencrypt.org. " + limits + leLimits},
		},
		{
			name: "another_acme_server", mutate: clusterIssuer,
			issuer: issuerForRenewTest("ClusterIssuer", "", "le", "True", "https://user:secret@acme.example.com:8443/dir?token=x"),
			want:   []string{"issuer_rate_limits: ClusterIssuer le uses the ACME server acme.example.com. " + limits},
		},
		{
			name: "acme_without_a_readable_server", mutate: clusterIssuer,
			issuer: issuerForRenewTest("ClusterIssuer", "", "le", "True", "::"),
			want:   []string{"issuer_rate_limits: ClusterIssuer le uses an ACME server. " + limits},
		},
		{
			name: "last_attempt_rate_limited", mutate: failedWith("The certificate request has failed to complete and will be retried: 429 urn:ietf:params:acme:error:rateLimited: too many certificates"),
			issuer: issuerForRenewTest("ClusterIssuer", "", "le", "True", "https://acme-v02.api.letsencrypt.org/directory"),
			want:   []string{"last_attempt_rate_limited: The certificate authority's rate limit refused the last attempt. Retrying before the rate limit ends fails again and makes the wait longer."},
		},
		{
			name: "last_attempt_failed_otherwise", mutate: failedWith("403 urn:ietf:params:acme:error:unauthorized"),
			issuer: issuerForRenewTest("ClusterIssuer", "", "le", "False", "https://acme.example.com/dir"),
			want: []string{
				"issuer_rate_limits: ClusterIssuer le uses the ACME server acme.example.com. " + limits,
				"issuer_not_ready: ClusterIssuer le isn't ready. cert-manager holds the request until it is, " + cantCancel,
			},
		},
		{
			name: "issuer_unreadable", issuerErr: forbidden,
			want: []string{"issuer_unchecked: Radar couldn't read Issuer shop/ca, so it can't tell whether it uses a public certificate authority. Those limit how often they issue for the same names."},
		},
		{
			name: "issuer_missing",
			want: []string{"issuer_not_ready: Issuer shop/ca doesn't exist. cert-manager holds the request until it does, " + cantCancel},
		},
		{
			name: "issuer_without_status", issuer: issuerForRenewTest("Issuer", "shop", "ca", "", nil),
			want: []string{"issuer_not_ready: Issuer shop/ca isn't ready. cert-manager holds the request until it is, " + cantCancel},
		},
		{
			name: "external_issuer",
			mutate: func(spec, _ map[string]any) {
				spec["issuerRef"] = map[string]any{"name": "pca", "kind": "AWSPCAClusterIssuer", "group": "awspca.cert-manager.io"}
			},
		},
		{
			name:   "kept_key",
			mutate: func(spec, _ map[string]any) { spec["privateKey"] = map[string]any{"rotationPolicy": "Never"} },
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
			want:   []string{"private_key_reused: If Secret web-tls already has a private key, the new certificate keeps it, because spec.privateKey.rotationPolicy is Never. If that key leaked, change the policy to Always first."},
		},
		{
			name:   "key_policy_not_set",
			mutate: func(spec, _ map[string]any) { delete(spec, "privateKey") },
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
			want:   []string{"private_key_reused: The new certificate may keep the private key in Secret web-tls, because spec.privateKey.rotationPolicy isn't set. cert-manager before 1.18 keeps the key then. If that key leaked, set the policy to Always first."},
		},
		{
			name: "secret_of_another_issuers_certificate", mutate: notReady("IncorrectIssuer"),
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
			others: []runtime.Object{otherCertificate("shop", "web-b", "web-tls"), otherCertificate("shop", "api", "api-tls"), otherCertificate("billing", "web-c", "web-tls")},
			want:   []string{"secret_shared: Secret web-tls is also used by Certificate web-b. This renewal replaces the certificate in it, whichever Certificate it was issued for."},
		},
		{
			name:   "secret_of_several_certificates",
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
			others: []runtime.Object{otherCertificate("shop", "web-b", "web-tls"), otherCertificate("shop", "web-c", "web-tls")},
			want:   []string{"secret_shared: Secret web-tls is also used by Certificates web-b, web-c. This renewal replaces the certificate in it, whichever Certificate it was issued for."},
		},
		{
			name: "secret_left_by_a_deleted_certificate", mutate: notReady("IncorrectCertificate"),
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
		},
		{
			name: "shared_secret_without_list_access", mutate: notReady("IncorrectCertificate"), listErr: forbidden,
			issuer: issuerForRenewTest("Issuer", "shop", "ca", "True", nil),
			want:   []string{"secret_shared: Secret web-tls holds a certificate issued for another Certificate. If that one still uses it, this renewal replaces its certificate."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := []runtime.Object{certificateForRenewTest(tc.mutate)}
			if tc.issuer != nil {
				objs = append(objs, tc.issuer)
			}
			call, fake := certificateRenewCall(append(objs, tc.others...)...)
			if tc.listErr != nil {
				fake.PrependReactor("list", "certificates", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, tc.listErr })
			}
			if tc.issuerErr != nil {
				fake.PrependReactor("get", "issuers", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, tc.issuerErr })
			}
			prev, err := previewCertificateRenew(t, call)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, w := range prev.Warnings {
				got = append(got, w.Code+": "+w.Message)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

type oneCertificateProvider struct{ cert *unstructured.Unstructured }

var certificateGVRForRenewTest = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

func (oneCertificateProvider) DetectProblems([]string) []k8s.Detection       { return nil }
func (oneCertificateProvider) DetectCAPIProblems([]string) []k8s.Detection   { return nil }
func (oneCertificateProvider) DetectGitOpsProblems([]string) []k8s.Detection { return nil }
func (oneCertificateProvider) DetectMissingRefs([]string) []k8s.Detection    { return nil }
func (oneCertificateProvider) DetectScheduling([]string) []k8s.Detection     { return nil }
func (oneCertificateProvider) DetectDynamicTerminatingProblems([]string, func(string, string, string) bool) []k8s.Detection {
	return nil
}
func (oneCertificateProvider) WatchedDynamic() []schema.GroupVersionResource {
	return []schema.GroupVersionResource{certificateGVRForRenewTest}
}
func (p oneCertificateProvider) ListDynamicReadOnly(gvr schema.GroupVersionResource, _ string) ([]*unstructured.Unstructured, error) {
	if gvr != certificateGVRForRenewTest {
		return nil, nil
	}
	return []*unstructured.Unstructured{p.cert}, nil
}
func (p oneCertificateProvider) ListDynamicAllNamespacesReadOnly(gvr schema.GroupVersionResource) ([]*unstructured.Unstructured, error) {
	return p.ListDynamicReadOnly(gvr, "")
}
func (oneCertificateProvider) KindForGVR(gvr schema.GroupVersionResource) string {
	if gvr != certificateGVRForRenewTest {
		return ""
	}
	return "Certificate"
}

func TestCertificateRenewAndIssueAgreeOnRateLimits(t *testing.T) {
	failedAt := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	cert := certificateForRenewTest(func(_, status map[string]any) {
		status["lastFailureTime"] = failedAt
		status["conditions"] = []any{
			map[string]any{"type": "Ready", "status": "False", "reason": "DoesNotExist", "observedGeneration": int64(2), "lastTransitionTime": failedAt},
			map[string]any{
				"type": "Issuing", "status": "False", "reason": "Failed", "observedGeneration": int64(2), "lastTransitionTime": failedAt,
				"message": "The certificate request has failed to complete and will be retried: 429 urn:ietf:params:acme:error:rateLimited: too many certificates",
			},
		}
	})
	found := issues.Compose(oneCertificateProvider{cert}, issues.Filters{Namespaces: []string{"shop"}, CanReadEvidence: func(issues.EvidenceRead) bool { return true }})
	if len(found) != 1 || found[0].Kind != "Certificate" {
		t.Fatalf("issues = %+v, want one for the Certificate", found)
	}

	call, _ := certificateRenewCall(cert, issuerForRenewTest("Issuer", "shop", "ca", "True", nil))
	prev, err := previewCertificateRenew(t, call)
	if err != nil {
		t.Fatal(err)
	}
	if len(prev.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want one", prev.Warnings)
	}
	_, advice, _ := strings.Cut(prev.Warnings[0].Message, "refused the last attempt. ")
	if advice == "" || !strings.HasSuffix(found[0].Action, advice) {
		t.Fatalf("dialog says %q, Issue says %q", prev.Warnings[0].Message, found[0].Action)
	}
	if strings.Contains(found[0].Action, "Renew now") {
		t.Fatalf("the Issue sends a rate-limited Certificate to Renew now: %q", found[0].Action)
	}
}
