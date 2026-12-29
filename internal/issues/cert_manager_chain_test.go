package issues

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	certGVR          = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	requestGVR       = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificaterequests"}
	issuerGVR        = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "issuers"}
	clusterIssuerGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}
	orderGVR         = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "orders"}
	challengeGVR     = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "challenges"}
)

type certCondition struct {
	typ, status, reason, message string
	at                           time.Time
}

func certObject(gvr schema.GroupVersionResource, kind, name, uid string, owner *unstructured.Unstructured, spec, status map[string]any, conds ...certCondition) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "uid": uid, "creationTimestamp": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	if kind != "ClusterIssuer" {
		meta["namespace"] = "shop"
	}
	if owner != nil {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": owner.GetAPIVersion(), "kind": owner.GetKind(), "name": owner.GetName(), "uid": string(owner.GetUID()), "controller": true}}
	}
	if status == nil {
		status = map[string]any{}
	}
	var list []any
	for _, c := range conds {
		list = append(list, map[string]any{"type": c.typ, "status": c.status, "reason": c.reason, "message": c.message, "lastTransitionTime": c.at.UTC().Format(time.RFC3339)})
	}
	if list != nil {
		status["conditions"] = list
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": gvr.GroupVersion().String(), "kind": kind, "metadata": meta, "spec": spec, "status": status}}
}

// certChain is one Certificate and what stands behind it, starting from a
// first issuance through a ready ClusterIssuer.
type certChain struct {
	cert                                           *unstructured.Unstructured
	requests, issuers, clusterIssuers, orders, chs []*unstructured.Unstructured
}

func issuerSpec(kind string) map[string]any {
	ref := map[string]any{"name": "le"}
	if kind != "" {
		ref["kind"] = kind
	}
	return map[string]any{"issuerRef": ref}
}

func readyIssuer() *unstructured.Unstructured {
	return certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "True"})
}

func newCertChain(issuing string, since time.Duration) *certChain {
	at := time.Now().Add(-since)
	return &certChain{clusterIssuers: []*unstructured.Unstructured{readyIssuer()}, cert: certObject(certGVR, "Certificate", "web", "cert-uid", nil, issuerSpec("ClusterIssuer"), nil,
		certCondition{"Ready", "False", "DoesNotExist", "Issuing certificate as Secret does not exist", at},
		certCondition{"Issuing", issuing, "DoesNotExist", "Issuing certificate as Secret does not exist", at})}
}

func (c *certChain) request(name, revision string, status map[string]any, conds ...certCondition) *unstructured.Unstructured {
	r := certObject(requestGVR, "CertificateRequest", name, name+"-uid", c.cert, issuerSpec("ClusterIssuer"), status, conds...)
	r.SetAnnotations(map[string]string{certificateRequestRevisionAnnotation: revision})
	c.requests = append(c.requests, r)
	return r
}

func (c *certChain) order(owner *unstructured.Unstructured, state, reason string) *unstructured.Unstructured {
	o := certObject(orderGVR, "Order", "web-1-order", "order-uid", owner, map[string]any{}, map[string]any{"state": state, "reason": reason})
	c.orders = append(c.orders, o)
	return o
}

func (c *certChain) challenge(owner *unstructured.Unstructured, name, domain, state, reason string, presented bool) {
	c.chs = append(c.chs, certObject(challengeGVR, "Challenge", name, name+"-uid", owner,
		map[string]any{"dnsName": domain, "type": "HTTP-01", "token": "sekrit-token", "key": "sekrit-key"},
		map[string]any{"state": state, "reason": reason, "presented": presented}))
}

func (c *certChain) provider() *fakeProvider {
	return &fakeProvider{
		dynamic: map[schema.GroupVersionResource][]*unstructured.Unstructured{
			certGVR: {c.cert}, requestGVR: c.requests, issuerGVR: c.issuers, clusterIssuerGVR: c.clusterIssuers, orderGVR: c.orders, challengeGVR: c.chs,
		},
		kinds: map[schema.GroupVersionResource]string{
			certGVR: "Certificate", requestGVR: "CertificateRequest", issuerGVR: "Issuer", clusterIssuerGVR: "ClusterIssuer", orderGVR: "Order", challengeGVR: "Challenge",
		},
		namespaced: map[schema.GroupVersionResource]bool{
			certGVR: true, requestGVR: true, issuerGVR: true, clusterIssuerGVR: false, orderGVR: true, challengeGVR: true,
		},
	}
}

func certFilters(denied ...string) Filters {
	return Filters{Namespaces: []string{"shop"}, CanReadEvidence: func(r EvidenceRead) bool {
		return !slices.Contains(denied, r.Resource)
	}}
}

func certificateIssue(t *testing.T, all []Issue) Issue {
	t.Helper()
	var found []Issue
	for _, i := range all {
		if i.Kind == "Certificate" {
			found = append(found, i)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one Certificate issue, got %+v", all)
	}
	return found[0]
}

func blockerOf(i Issue) string {
	if i.DiagnosticContext == nil {
		return ""
	}
	for _, f := range i.DiagnosticContext.Facts {
		if f.Type == factCertificateIssuance {
			return f.Refs[0].Kind + "/" + f.Refs[0].Name
		}
	}
	return ""
}

var pendingRequest = certCondition{typ: "Ready", status: "False", reason: "Pending", message: "Waiting on certificate issuance"}
var approvedRequest = certCondition{typ: "Approved", status: "True", reason: "cert-manager.io"}

func TestCertificateIssueNamesWhereIssuanceStopped(t *testing.T) {
	for _, tc := range []struct {
		name    string
		issuing string
		build   func(c *certChain)
		denied  []string
		reason  string
		blocker string
		want    []string
		action  string
		not     []string
	}{
		{name: "issuer missing", issuing: "True", build: func(c *certChain) {
			c.clusterIssuers = nil
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "CertificateRequest/web-1", want: []string{`ClusterIssuer "le" doesn't exist`}, action: `Create ClusterIssuer "le"`},
		{name: "issuer not ready", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			c.clusterIssuers = []*unstructured.Unstructured{certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "False", reason: "ErrInitIssuer", message: "account key rejected"})}
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "ClusterIssuer/le", want: []string{`ClusterIssuer "le" isn't ready`, "account key rejected."}},
		{name: "issuer's report holds a password", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			c.clusterIssuers = []*unstructured.Unstructured{certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "False", message: `Get "https://admin:hunter2secret@acme.example.com": refused`})}
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "ClusterIssuer/le", want: []string{"@acme.example.com"}, not: []string{"hunter2secret"}},
		{name: "issuer's report holds a password on its own line", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			c.clusterIssuers = []*unstructured.Unstructured{certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "False", message: "login failed: password:\nhunter2secret"})}
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "ClusterIssuer/le", want: []string{"login failed"}, not: []string{"hunter2secret"}},
		{name: "issuer unreadable", issuing: "True", denied: []string{"clusterissuers"}, build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			c.clusterIssuers = []*unstructured.Unstructured{certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "False", reason: "ErrInitIssuer", message: "account key rejected"})}
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "CertificateRequest/web-1", want: []string{"Waiting on certificate issuance", "You don't have access to ClusterIssuers,"}, not: []string{"account key rejected", "doesn't exist", "isn't ready"}},
		{name: "denied request", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, certCondition{typ: "Denied", status: "True", reason: "policy", message: "wildcards are not allowed"}, certCondition{typ: "Ready", status: "False", reason: "Denied"})
		}, reason: ReasonCertificateIssuanceFailed, blocker: "CertificateRequest/web-1", want: []string{"denied", "wildcards are not allowed"}, action: `delete CertificateRequest "web-1", then run this against the certificate's cluster: cmctl renew web -n shop`},
		{name: "invalid request", issuing: "False", build: func(c *certChain) {
			c.request("web-1", "1", nil, certCondition{typ: "InvalidRequest", status: "True", message: "usages differ"})
		}, reason: ReasonCertificateIssuanceFailed, blocker: "CertificateRequest/web-1", want: []string{"invalid", "usages differ"}},
		{name: "request failed", issuing: "False", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "vault said no"})
		}, reason: ReasonCertificateIssuanceFailed, blocker: "CertificateRequest/web-1", want: []string{"vault said no"}, action: "cmctl renew web -n shop (or use Renew now on the Certificate's page in Radar, if it is offered)"},
		{name: "order rejected", issuing: "False", build: func(c *certChain) {
			r := c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: `order is in "errored" state`})
			c.order(r, "errored", "forbidden by policy")
		}, reason: ReasonCertificateIssuanceFailed, blocker: "Order/web-1-order", want: []string{"forbidden by policy"}},
		{name: "challenge failed", issuing: "False", build: func(c *certChain) {
			r := c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: `order is in "invalid" state`})
			o := c.order(r, "invalid", "")
			c.challenge(o, "ch-a", "ok.example.com", "valid", "", true)
			c.challenge(o, "ch-b", "bad.example.com", "invalid", "404 from bad.example.com", true)
		}, reason: ReasonCertificateIssuanceFailed, blocker: "Challenge/ch-b", want: []string{"bad.example.com", "404 from"}, action: "port 80", not: []string{"ok.example.com", "sekrit"}},
		{name: "challenge errored, order still pending", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "errored", "unexpected non-ACME API error: timeout", false)
		}, reason: ReasonCertificateIssuanceFailed, blocker: "Challenge/ch-a", want: []string{"non-ACME API error: timeout"}, action: `Fix what is reported. If the Order stays "pending" for more than a few minutes, cert-manager won't retry on its own: delete CertificateRequest "web-1"`},
		{name: "challenge invalid, order still pending", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "invalid", "404 from a.example.com", true)
		}, reason: ReasonCertificateIssuanceFailed, blocker: "Challenge/ch-a", want: []string{"404 from"}, action: `(the full path ends with the spec.token of Challenge "ch-a"). If the Order stays "pending"`},
		{name: "challenge rate limited, order still pending", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "errored", "429 urn:ietf:params:acme:error:rateLimited: slow down", false)
		}, reason: ReasonCertificateIssuanceFailed, blocker: "Challenge/ch-a", want: []string{"slow down"}, action: "Retrying before the rate limit ends fails again and makes the wait longer. If the Order is still \"pending\" after it ends, delete"},
		{name: "challenge errored, order finalizing", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "processing", "")
			c.challenge(o, "ch-a", "a.example.com", "errored", "context deadline exceeded", true)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{"domain checks passed"}, not: []string{"deadline"}, action: "Read the events of Order"},
		{name: "challenge waiting", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "pending", "", true)
			c.challenge(o, "ch-b", "b.example.com", "pending", "no such host", true)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Challenge/ch-b", want: []string{"The domain check for b.example.com hasn't passed yet: no such host.", "1 other domain check"}},
		{name: "challenge not set up", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "pending", "no ingress class", false)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Challenge/ch-a", want: []string{"couldn't set up the HTTP-01 domain check for a.example.com", "no ingress class"}},
		{name: "challenges unreadable", issuing: "True", denied: []string{"challenges"}, build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "pending", "no such host", true)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{`You don't have access to Challenges in namespace "shop"`}, not: []string{"no such host", "a.example.com", "ch-a"}},
		{name: "order pending, no open challenge", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "valid", "", true)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{"still pending"}, not: []string{"checks passed"}, action: "Read the events of Order"},
		{name: "order without challenges", issuing: "True", build: func(c *certChain) {
			c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{"hasn't started the domain checks"}, action: "events of Order"},
		{name: "valid order, request still failed", issuing: "False", build: func(c *certChain) {
			c.order(c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "bad chain"}), "valid", "")
		}, reason: ReasonCertificateIssuanceFailed, blocker: "CertificateRequest/web-1", want: []string{"bad chain"}},
		{name: "order finalizing without challenges", issuing: "True", denied: []string{"challenges"}, build: func(c *certChain) {
			c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "ready", "")
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{"domain checks passed"}, not: []string{"access to Challenges"}},
		{name: "signed, not stored", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "True", reason: "Issued"})
		}, reason: ReasonCertificateIssuanceWaiting, want: []string{"hasn't stored it"}},
		{name: "order retrying", issuing: "True", build: func(c *certChain) {
			c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "429 rate limited")
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "Order/web-1-order", want: []string{"429 rate limited"}},
		{name: "issuer broken during an order", issuing: "True", build: func(c *certChain) {
			o := c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", "")
			c.challenge(o, "ch-a", "a.example.com", "pending", "no such host", true)
			c.clusterIssuers = nil
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "CertificateRequest/web-1", want: []string{`ClusterIssuer "le" doesn't exist`}},
		{name: "external issuer reports an error", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "SigningError", message: "HSM offline"})
		}, reason: ReasonCertificateIssuanceFailed, blocker: "CertificateRequest/web-1", want: []string{"HSM offline"}},
		{name: "waiting for approval", issuing: "True", build: func(c *certChain) {
			c.request("web-1", "1", nil)
		}, reason: ReasonCertificateIssuanceWaiting, blocker: "CertificateRequest/web-1", want: []string{"waiting for approval"}},
		{name: "requests unreadable, failed", issuing: "False", denied: []string{"certificaterequests"}, build: func(c *certChain) {
			c.request("web-1", "1", nil, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "vault said no"})
		}, reason: ReasonCertificateIssuanceFailed, want: []string{"last attempt", "You don't have access to CertificateRequests"}, not: []string{"vault said no", "web-1"}},
		{name: "requests unreadable, waiting", issuing: "True", denied: []string{"certificaterequests"}, build: func(c *certChain) {
			c.request("web-1", "1", nil, pendingRequest)
		}, reason: ReasonCertificateIssuanceWaiting, want: []string{`from ClusterIssuer "le"`, "You don't have access to CertificateRequests"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCertChain(tc.issuing, time.Hour)
			tc.build(c)
			for _, grouped := range []bool{false, true} {
				f := certFilters(tc.denied...)
				f.Grouped = grouped
				got := certificateIssue(t, Compose(c.provider(), f))
				if got.Reason != tc.reason || blockerOf(got) != tc.blocker {
					t.Fatalf("grouped=%v reason %q blocker %q: %+v", grouped, got.Reason, blockerOf(got), got)
				}
				for _, want := range tc.want {
					if !strings.Contains(got.Message, want) {
						t.Errorf("message %q lacks %q", got.Message, want)
					}
				}
				if got.Action == "" || !strings.Contains(got.Action, tc.action) {
					t.Errorf("action %q lacks %q", got.Action, tc.action)
				}
				if strings.Contains(got.Action, "Renew now") && (tc.reason == ReasonCertificateIssuanceWaiting || strings.Contains(got.Action, "delete CertificateRequest")) {
					t.Errorf("action %q names Renew now where renewing isn't the next step", got.Action)
				}
				for _, not := range tc.not {
					if strings.Contains(got.Message+got.Action, not) {
						t.Errorf("%q must not appear in %q / %q", not, got.Message, got.Action)
					}
				}
			}
		})
	}
}

func TestCertificateIssueIgnoresOtherAttempts(t *testing.T) {
	failed := certCondition{typ: "Ready", status: "False", reason: "Failed", message: "old failure"}
	before := map[string]any{"failureTime": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)}
	for name, build := range map[string]func(c *certChain){
		"previous attempt":  func(c *certChain) { c.request("web-1", "1", before, failed) },
		"other revision":    func(c *certChain) { c.request("web-4", "4", nil, failed) },
		"no revision":       func(c *certChain) { c.request("web-1", "", nil, failed) },
		"another issuer":    func(c *certChain) { c.request("web-1", "1", nil, failed).Object["spec"] = issuerSpec("Issuer") },
		"ambiguous attempt": func(c *certChain) { c.request("web-1", "1", nil, failed); c.request("web-1b", "1", nil, failed) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCertChain("True", time.Hour)
			build(c)
			got := certificateIssue(t, Compose(c.provider(), certFilters()))
			if strings.Contains(got.Message, "old failure") || len(got.AffectedRefs) != 0 || got.Reason != "Ready: DoesNotExist" {
				t.Fatalf("explained from another attempt: %+v", got)
			}
		})
	}
}

func TestCertificateIssueQuotesTheFailureOverALeftoverRequest(t *testing.T) {
	for name, conds := range map[string][]certCondition{
		"untouched": nil,
		"pending":   {approvedRequest, pendingRequest},
		"signed":    {approvedRequest, {typ: "Ready", status: "True", reason: "Issued"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCertChain("False", time.Hour)
			status := c.cert.Object["status"].(map[string]any)
			status["failedIssuanceAttempts"] = int64(3)
			status["conditions"].([]any)[1].(map[string]any)["message"] = "No policy allows wildcard names"
			c.request("web-1", "1", nil, conds...)
			got := certificateIssue(t, Compose(c.provider(), certFilters()))
			if got.Reason != ReasonCertificateIssuanceFailed || !strings.Contains(got.Message, "No policy allows wildcard names. 3 attempts in a row have failed.") || strings.Contains(got.Message, "waiting") || blockerOf(got) != "" {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestCertificateIssueDoesNotCallASuccessAFailure(t *testing.T) {
	c := newCertChain("False", time.Hour)
	issuing := c.cert.Object["status"].(map[string]any)["conditions"].([]any)[1].(map[string]any)
	issuing["reason"], issuing["message"] = "Issued", "The certificate has been successfully issued"
	got := certificateIssue(t, Compose(c.provider(), certFilters()))
	if got.Reason != "Ready: DoesNotExist" || strings.Contains(got.Message, "failed") {
		t.Fatalf("%+v", got)
	}
}

func TestCertificateIssueWithoutARequest(t *testing.T) {
	const want = "hasn't created a request"
	for name, tc := range map[string]struct {
		build  func(c *certChain)
		denied string
		want   bool
	}{
		"none":            {build: func(*certChain) {}, want: true},
		"another owner's": {build: func(c *certChain) { c.request("web-1", "1", nil).SetOwnerReferences(nil) }, want: true},
		"several":         {build: func(c *certChain) { c.request("web-1", "1", nil); c.request("web-1b", "1", nil) }},
		"an older one":    {build: func(c *certChain) { c.request("web-4", "4", nil) }},
		"unreadable":      {build: func(*certChain) {}, denied: "certificaterequests"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCertChain("True", time.Hour)
			tc.build(c)
			got := certificateIssue(t, Compose(c.provider(), certFilters(tc.denied)))
			if strings.Contains(got.Message, want) != tc.want || strings.Contains(got.Action, `events of Certificate "web"`) != tc.want {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestCertificateIssueShowsOnAnOrderWithoutItsCertificate(t *testing.T) {
	c := newCertChain("True", time.Hour)
	waiting := pendingRequest
	waiting.message = "Waiting for order-controller to add certificate data to Order shop/web-1-order"
	c.order(c.request("web-1", "1", nil, approvedRequest, waiting), "valid", "")
	got := certificateIssue(t, Compose(c.provider(), certFilters()))
	if !slices.ContainsFunc(got.AffectedRefs, func(r Ref) bool { return r.Kind == "Order" }) || !strings.Contains(got.Message, "add certificate data") {
		t.Fatalf("%+v", got)
	}
}

func TestCertificateIssueFollowsTheRequestsOrder(t *testing.T) {
	c := newCertChain("True", time.Hour)
	waiting := pendingRequest
	waiting.message = `Waiting on certificate issuance from order shop/web-1-order: "pending"`
	r := c.request("web-1", "1", nil, approvedRequest, waiting)
	c.order(r, "pending", "rate limited")
	c.order(r, "pending", "from another profile").SetName("web-1-order-2")
	if got := certificateIssue(t, Compose(c.provider(), certFilters())); blockerOf(got) != "Order/web-1-order" || !strings.Contains(got.Message, "rate limited") {
		t.Fatalf("%+v", got)
	}

	c = newCertChain("False", time.Hour)
	c.order(c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "CSR rejected"}), "pending", "")
	if got := certificateIssue(t, Compose(c.provider(), certFilters())); got.Reason != ReasonCertificateIssuanceFailed || !strings.Contains(got.Message, "CSR rejected") {
		t.Fatalf("a waiting order hid the request's failure: %+v", got)
	}
}

func TestCertificateIssueHoldsBackObjectsTheSurfaceWontOpen(t *testing.T) {
	c := newCertChain("False", time.Hour)
	o := c.order(c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "order failed"}), "invalid", "")
	c.challenge(o, "ch-a", "a.example.com", "invalid", "404 from a.example.com", true)
	c.challenge(o, "ch-ok", "ok.example.com", "valid", "", true)
	if refs := certificateIssue(t, Compose(c.provider(), certFilters())).AffectedRefs; len(refs) != 3 {
		t.Fatalf("a passed challenge is not part of the problem: %+v", refs)
	}
	f := certFilters()
	f.CanReadRelated = func(r Ref) bool { return r.Kind != "Challenge" }
	got := certificateIssue(t, Compose(c.provider(), f))
	if blockerOf(got) != "Order/web-1-order" || strings.Contains(got.Message+got.Action, "a.example.com") || !strings.Contains(got.Message, "You don't have access to Challenges") {
		t.Fatalf("%+v", got)
	}
}

func TestCertificateIssueDoesNotRevealWhetherAnObjectExists(t *testing.T) {
	for _, denied := range []string{"ClusterIssuer", "Challenge"} {
		var messages []string
		for _, exists := range []bool{true, false} {
			c := newCertChain("True", time.Hour)
			r := c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			if !exists {
				c.clusterIssuers = nil
			}
			if denied == "Challenge" {
				c.clusterIssuers = []*unstructured.Unstructured{readyIssuer()}
				o := c.order(r, "pending", "")
				if exists {
					c.challenge(o, "ch-a", "a.example.com", "pending", "no such host", true)
				}
			}
			f := certFilters()
			f.CanReadRelated = func(r Ref) bool { return r.Kind != denied }
			messages = append(messages, certificateIssue(t, Compose(c.provider(), f)).Message)
		}
		if messages[0] != messages[1] || !strings.Contains(messages[0], "You don't have access to "+denied+"s") {
			t.Fatalf("%s: %q", denied, messages)
		}
	}
}

func TestCertificateFirstIssuanceGrace(t *testing.T) {
	set := func(c *certChain, value any, field string) {
		_ = unstructured.SetNestedField(c.cert.Object, value, "status", field)
	}
	missingIssuer := func(c *certChain) {
		c.request("web-1", "1", nil, approvedRequest, pendingRequest)
		c.clusterIssuers = nil
	}
	for _, tc := range []struct {
		name  string
		age   time.Duration
		build func(c *certChain)
		deny  []string
		want  bool
	}{
		{name: "just started", age: time.Minute},
		{name: "past the grace", age: certificateFirstIssuanceGrace + time.Second, want: true},
		{name: "reissue", age: time.Minute, build: func(c *certChain) { set(c, int64(1), "revision") }, want: true},
		{name: "failed before", age: time.Minute, build: func(c *certChain) { set(c, int64(1), "failedIssuanceAttempts") }, want: true},
		{name: "denied at once", age: time.Minute, build: func(c *certChain) {
			c.request("web-1", "1", nil, certCondition{typ: "Denied", status: "True"})
		}, want: true},
		{name: "challenge failed at once", age: time.Minute, build: func(c *certChain) {
			c.challenge(c.order(c.request("web-1", "1", nil, approvedRequest, pendingRequest), "pending", ""), "ch", "a.example.com", "invalid", "404", true)
		}, want: true},
		{name: "issuer doesn't exist", age: time.Minute, build: missingIssuer, want: true},
		{name: "issuer the caller can't see", age: time.Minute, build: missingIssuer, deny: []string{"clusterissuers"}},
		{name: "issuer not ready yet", age: time.Minute, build: func(c *certChain) {
			missingIssuer(c)
			c.clusterIssuers = []*unstructured.Unstructured{certObject(clusterIssuerGVR, "ClusterIssuer", "le", "ci", nil, map[string]any{}, nil, certCondition{typ: "Ready", status: "False"})}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCertChain("True", tc.age)
			if tc.build != nil {
				tc.build(c)
			}
			if got := Compose(c.provider(), certFilters(tc.deny...)); (len(got) == 1) != tc.want {
				t.Fatalf("want issue %v, got %+v", tc.want, got)
			}
		})
	}
}

func TestCertificateFirstIssuanceExplainsAMissingSecret(t *testing.T) {
	missing := func(kind, namespace, secret string) k8s.Detection {
		return k8s.Detection{Kind: kind, Namespace: namespace, Name: "web", Severity: "warning", Reason: "Missing Secret", Message: `references Secret "` + secret + `" which does not exist`}
	}
	withheld := missing("Canary", "shop", "web-tls")
	withheld.RequiredReads = []EvidenceRead{{Resource: "secrets", Namespace: "shop", Verb: "list"}}
	for _, tc := range []struct {
		name string
		row  k8s.Detection
		want bool
	}{
		{"pod", missing("Pod", "shop", "web-tls"), true},
		{"ingress", missing("Ingress", "shop", "web-tls"), true},
		{"another secret", missing("Pod", "shop", "other"), false},
		{"another namespace", missing("Pod", "blog", "web-tls"), false},
		{"withheld from the caller", withheld, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCertChain("True", time.Minute)
			c.cert.Object["spec"].(map[string]any)["secretName"] = "web-tls"
			c.request("web-1", "1", nil, approvedRequest, pendingRequest)
			p := c.provider()
			p.missingRefs = []k8s.Detection{tc.row}
			p.secretProducer = map[string]secretProducerResult{"shop/web": {name: "web-tls", pods: []Ref{{Kind: "Pod", Namespace: "shop", Name: "web"}}}}
			f := certFilters("secrets")
			f.Grouped = true
			all := Compose(p, f)
			if slices.ContainsFunc(all, func(i Issue) bool { return i.Kind == "Certificate" }) != tc.want {
				t.Fatalf("want the Certificate's Issue %v, got %+v", tc.want, all)
			}
			for _, i := range all {
				if tc.name == "pod" && i.Kind == "Pod" && (i.IncidentParent == nil || i.IncidentParent.ID != certificateIssue(t, all).ID) {
					t.Fatalf("the Pod's Issue lost its cause: %+v", i)
				}
			}
		})
	}
}

func TestCertificateRetryAdviceRespectsRateLimits(t *testing.T) {
	for reason, wantRetry := range map[string]bool{
		"429 urn:ietf:params:acme:error:rateLimited: too many certificates already issued": false,
		"400 urn:ietf:params:acme:error:rejectedIdentifier: forbidden by policy":           true,
	} {
		c := newCertChain("False", time.Hour)
		c.order(c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "order failed"}), "errored", reason)
		got := certificateIssue(t, Compose(c.provider(), certFilters()))
		if strings.Contains(got.Action, "cmctl renew") != wantRetry || strings.Contains(got.Action, "Renew now") != wantRetry || got.Cause != got.Message {
			t.Fatalf("%+v", got)
		}
	}
}

func TestCertificateIssueKeepsExpiry(t *testing.T) {
	c := newCertChain("False", time.Hour)
	conds := c.cert.Object["status"].(map[string]any)["conditions"].([]any)
	conds[0].(map[string]any)["reason"] = "Expired"
	conds[0].(map[string]any)["message"] = "Certificate expired on Tue"
	c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "vault said no"})
	got := certificateIssue(t, Compose(c.provider(), certFilters()))
	if !strings.HasPrefix(got.Message, "Certificate expired on Tue. ") || !strings.Contains(got.Message, "vault said no") {
		t.Fatal(got.Message)
	}
}

func TestFailedCertificateRequestFoldsIntoItsCertificate(t *testing.T) {
	c := newCertChain("False", time.Hour)
	c.request("web-1", "1", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "vault said no"})
	c.requests = append(c.requests, certObject(requestGVR, "CertificateRequest", "manual", "manual-uid", nil, issuerSpec("ClusterIssuer"), nil, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "other"}))

	var names []string
	for _, i := range Compose(c.provider(), certFilters()) {
		names = append(names, i.Kind+"/"+i.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Certificate/web", "CertificateRequest/manual"}) {
		t.Fatalf("got %v", names)
	}

	f := certFilters()
	related := RelatedIssues(c.provider(), RelatedIssueOptions{Namespaces: f.Namespaces, CanReadEvidence: f.CanReadEvidence, CanReadRelated: func(Ref) bool { return true }}, "cert-manager.io", "CertificateRequest", "shop", "web-1")
	if len(related) != 1 || related[0].Kind != "Certificate" {
		t.Fatalf("the request's page lost its failure: %+v", related)
	}

	for kind, want := range map[string]int{"CertificateRequest": 2, "Order": 0, "Certificate": 1} {
		only := certFilters()
		only.Kinds = []string{kind}
		got := Compose(c.provider(), only)
		if len(got) != want {
			t.Fatalf("kind=%s: want %d, got %+v", kind, want, got)
		}
		for _, i := range got {
			if i.Name == "web-1" {
				t.Fatalf("kind=%s brought back the folded request: %+v", kind, got)
			}
		}
	}

	hidden := certFilters()
	hidden.CanReadSubject = func(r Ref) bool { return r.Kind != "Certificate" }
	if got := Compose(c.provider(), hidden); len(got) != 2 || got[0].Kind != "CertificateRequest" || got[1].Kind != "CertificateRequest" {
		t.Fatalf("a caller who can't see the Certificate lost the request's failure: %+v", got)
	}

	c.cert.Object["spec"] = issuerSpec("Issuer")
	if got := Compose(c.provider(), certFilters()); len(got) != 3 {
		t.Fatalf("a request the Certificate's issue doesn't cover was dropped: %+v", got)
	}
}

func TestCertificateRenewalFailureNamesTheCause(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	c := &certChain{cert: renewalCertificate(now)}
	c.cert.SetUID("cert-uid")
	c.cert.Object["spec"] = issuerSpec("ClusterIssuer")
	_ = unstructured.SetNestedField(c.cert.Object, int64(3), "status", "revision")
	c.cert.SetAPIVersion("cert-manager.io/v1")
	c.cert.SetKind("Certificate")
	r := c.request("web-4", "4", nil, approvedRequest, certCondition{typ: "Ready", status: "False", reason: "Failed", message: "order invalid"})
	c.challenge(c.order(r, "invalid", ""), "ch", "a.example.com", "invalid", "404 from a.example.com", true)
	got := certificateIssue(t, Compose(c.provider(), certFilters()))
	if got.Reason != ReasonCertificateRenewalFailed || blockerOf(got) != "Challenge/ch" || !strings.Contains(got.Message, "404 from a.example.com") {
		t.Fatalf("%+v", got)
	}
}

func TestDeniedCertificateRequestPageIssues(t *testing.T) {
	c := newCertChain("False", time.Hour)
	denied := certCondition{typ: "Denied", status: "True", reason: "Policy", message: "wildcards are not allowed"}
	c.request("web-1", "1", nil, denied)
	c.requests = append(c.requests,
		certObject(requestGVR, "CertificateRequest", "manual", "manual-uid", nil, issuerSpec("Issuer"), nil, denied),
		certObject(requestGVR, "CertificateRequest", "rejected", "rejected-uid", nil, issuerSpec("Issuer"), nil, denied,
			certCondition{typ: "Ready", status: "False", reason: "Denied", message: "Request denied"}),
	)
	f := certFilters()
	page := func(name string) []Issue {
		return RelatedIssues(c.provider(), RelatedIssueOptions{Namespaces: f.Namespaces, CanReadEvidence: f.CanReadEvidence, CanReadRelated: func(Ref) bool { return true }}, "cert-manager.io", "CertificateRequest", "shop", name)
	}
	if got := page("web-1"); len(got) != 1 || got[0].Kind != "Certificate" || !strings.Contains(got[0].Message, denied.message) {
		t.Fatalf("owned request: %+v", got)
	}
	if got := page("manual"); len(got) != 0 {
		t.Fatalf("standalone Denied without Ready=False: %+v", got)
	}
	if got := page("rejected"); len(got) != 1 || got[0].Reason != "Ready: Denied" || got[0].Message != "Request denied" {
		t.Fatalf("standalone Ready=False: %+v", got)
	}
}
