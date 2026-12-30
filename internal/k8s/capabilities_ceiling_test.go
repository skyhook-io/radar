package k8s

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

// reviewServer answers SubjectAccessReviews (the user's permissions, asked
// by Radar; bob has none) from user and SelfSubjectAccessReviews on the constrained verb
// (Radar's ceiling) from ceiling, both keyed "verb resource namespace".
func installReviewServer(t *testing.T, user, ceiling map[string]bool) func() [][]string {
	t.Helper()
	var mu sync.Mutex
	var groupsSeen [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		resource := func(a *authv1.ResourceAttributes) string {
			res := a.Resource
			if a.Subresource != "" {
				res += "/" + a.Subresource
			}
			return res
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authv1.SelfSubjectAccessReview
			if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			a := review.Spec.ResourceAttributes
			verb, ok := strings.CutPrefix(a.Verb, "impersonate-on:user-info:")
			review.Status.Allowed = ok && ceiling[verb+" "+resource(a)+" "+a.Namespace]
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authv1.SubjectAccessReview
			if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			groupsSeen = append(groupsSeen, review.Spec.Groups)
			mu.Unlock()
			if review.Spec.User == "erin" {
				http.Error(w, "authorizer unavailable", http.StatusInternalServerError)
				return
			}
			a := review.Spec.ResourceAttributes
			switch review.Spec.User {
			case "frank", "deny-with-error", "allow-with-error":
				review.Status.Denied = review.Spec.User == "deny-with-error"
				review.Status.Allowed = review.Spec.User == "allow-with-error"
				review.Status.EvaluationError = "webhook unavailable"
				_ = json.NewEncoder(w).Encode(review)
				return
			}
			review.Status.Allowed = review.Spec.User != "bob" && (user[a.Verb+" "+resource(a)+" "+a.Namespace] || user[a.Verb+" "+resource(a)+" *"])
			_ = json.NewEncoder(w).Encode(review)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL, BearerToken: "radar-sa", QPS: 1000, Burst: 1000}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	clientMu.Lock()
	previous := installedConn.Load()
	installedConn.Store(installedConnectionLocked(cfg, &sharedKubernetesClients{clientset: client}))
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		installedConn.Store(previous)
		clientMu.Unlock()
	})
	return func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), groupsSeen...)
	}
}

var adminEverywhere = map[string]bool{
	"patch deployments *": true, "create pods/exec *": true, "get pods/log *": true, "create secrets *": true,
	"update pods/ephemeralcontainers *": true, "patch nodes *": true,
}

func TestUserCapabilitiesEvaluationError(t *testing.T) {
	for _, mode := range []string{"legacy", "constrained"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "constrained" {
				setConstrained(t)
			}
			installReviewServer(t, nil, map[string]bool{"create pods/exec ": true, "create pods/exec shop": true})
			for _, tc := range []struct {
				user                string
				allowed, incomplete bool
				reason              AccessReason
			}{
				{"frank", false, true, ReasonCheckFailed},
				{"deny-with-error", false, false, ReasonUserDenied},
				{"allow-with-error", true, false, ""},
			} {
				user := &pkgauth.User{Username: tc.user}
				caps, err := CheckCapabilitiesForUser(t.Context(), user)
				if err != nil {
					t.Fatal(err)
				}
				ns, err := CheckNamespaceCapabilitiesForUser(t.Context(), user, "shop")
				if err != nil {
					t.Fatal(err)
				}
				if caps.Exec != tc.allowed || caps.ChecksIncomplete != tc.incomplete || ns.Exec != tc.allowed || ns.Errors.Exec != tc.incomplete {
					t.Errorf("%s: exec=%v incomplete=%v, namespace exec=%v failed=%v", tc.user, caps.Exec, caps.ChecksIncomplete, ns.Exec, ns.Errors.Exec)
				}
				if mode == "constrained" && (caps.Reasons["exec"] != tc.reason || ns.Reasons["exec"] != tc.reason) {
					t.Errorf("%s: exec reasons = %q, %q, want %q", tc.user, caps.Reasons["exec"], ns.Reasons["exec"], tc.reason)
				}
			}
		})
	}
}

func TestUserCapabilitiesLegacyIgnoreCeiling(t *testing.T) {
	groups := installReviewServer(t, adminEverywhere, map[string]bool{})
	caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}})
	if err != nil {
		t.Fatal(err)
	}
	if !caps.WorkloadWrites.Deployments || !caps.Exec || !caps.NodeWrite || caps.Reasons != nil || caps.NodeDebug != nil {
		t.Fatalf("legacy caps = deployments %v exec %v nodes %v reasons %v", caps.WorkloadWrites.Deployments, caps.Exec, caps.NodeWrite, caps.Reasons)
	}
	for _, g := range groups() {
		if slices.Contains(g, "system:authenticated") {
			t.Fatalf("legacy SAR groups changed: %v", g)
		}
	}
}

func TestUserCapabilitiesNodeDebugFollowsItsGrant(t *testing.T) {
	setConstrained(t)
	admin := map[string]bool{"create pods *": true, "create pods/exec *": true}
	installReviewServer(t, admin, map[string]bool{"create pods default": true, "create pods/exec default": true})
	caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}})
	if err != nil {
		t.Fatal(err)
	}
	if caps.Exec || caps.NodeDebug == nil || !*caps.NodeDebug {
		t.Fatalf("node-debug alone: exec %v nodeDebug %v, want the node terminal without cluster-wide exec", caps.Exec, caps.NodeDebug)
	}
	if _, ok := caps.Reasons["nodeDebug"]; ok {
		t.Fatalf("an allowed node terminal has no reason: %v", caps.Reasons)
	}

	installReviewServer(t, admin, map[string]bool{"create pods/exec default": true})
	caps, err = CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "carol", Groups: []string{"devs"}})
	if err != nil {
		t.Fatal(err)
	}
	if caps.NodeDebug == nil || *caps.NodeDebug || caps.Reasons["nodeDebug"] != ReasonRadarCeiling || caps.Needs["nodeDebug"].String() != "node-debug" {
		t.Fatalf("shell in default without node-debug: nodeDebug %v reason %q need %q", caps.NodeDebug, caps.Reasons["nodeDebug"], caps.Needs["nodeDebug"].String())
	}
}

func TestUserCapabilitiesConstrainedAndTheCeiling(t *testing.T) {
	setConstrained(t)
	groups := installReviewServer(t, adminEverywhere, map[string]bool{
		"patch deployments shop":    true,
		"get pods/log ":             true,
		"create pods/exec shop":     true,
		"patch statefulsets shop":   true,
		"create secrets shop":       true,
		"get pods/log shop":         true,
		"create pods/exec payments": true,
	})

	caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}})
	if err != nil {
		t.Fatal(err)
	}
	if caps.WorkloadWrites.Deployments || caps.NodeWrite || caps.Exec {
		t.Fatalf("cluster-wide writes must follow the ceiling: %+v", caps.WorkloadWrites)
	}
	if !caps.Logs {
		t.Fatal("logs: both allow cluster-wide")
	}
	for _, key := range []string{"workloadWrites.deployments", "nodeWrite", "exec"} {
		if caps.Reasons[key] != ReasonRadarCeiling {
			t.Errorf("reason[%s] = %q, want radar_ceiling", key, caps.Reasons[key])
		}
	}
	if _, ok := caps.Reasons["logs"]; ok {
		t.Error("an allowed capability has no reason")
	}
	for _, g := range groups() {
		if !slices.Contains(g, "system:authenticated") {
			t.Fatalf("constrained SAR groups lack system:authenticated: %v", g)
		}
	}

	shop, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !shop.WorkloadWrites.Deployments || !shop.Exec || shop.WorkloadWrites.DaemonSets {
		t.Fatalf("shop = %+v", shop)
	}
	// alice may not patch DaemonSets herself, so her own denial leads there.
	if shop.Reasons["workloadWrites.daemonSets"] != ReasonUserDenied || shop.Reasons["podDebug"] != ReasonRadarCeiling {
		t.Fatalf("shop reasons = %v", shop.Reasons)
	}

	other, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}}, "other")
	if err != nil {
		t.Fatal(err)
	}
	if other.WorkloadWrites.Deployments || other.Reasons["workloadWrites.deployments"] != ReasonRadarCeiling {
		t.Fatalf("other = %+v reasons %v", other.WorkloadWrites, other.Reasons)
	}

	// The ceiling allows exec in payments, but bob can't.
	bob, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "bob", Groups: nil}, "payments")
	if err != nil {
		t.Fatal(err)
	}
	if bob.Exec || bob.Reasons["exec"] != ReasonUserDenied {
		t.Fatalf("bob exec = %v reason %q", bob.Exec, bob.Reasons["exec"])
	}

	// Neither the ceiling nor bob allows Deployment patches in other: bob's
	// own denial leads, and no grant is named.
	bob, err = CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "bob", Groups: nil}, "other")
	if err != nil {
		t.Fatal(err)
	}
	if _, named := bob.Needs["workloadWrites.deployments"]; bob.WorkloadWrites.Deployments || bob.Reasons["workloadWrites.deployments"] != ReasonUserDenied || named {
		t.Fatalf("bob in other = %v reason %q needs %v", bob.WorkloadWrites.Deployments, bob.Reasons["workloadWrites.deployments"], bob.Needs)
	}

	// erin's own check fails. Where the ceiling refuses, its refusal stands;
	// where it allows, the answer is unknown, never allowed.
	erin, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "erin", Groups: nil}, "other")
	if err != nil {
		t.Fatal(err)
	}
	if erin.WorkloadWrites.Deployments || erin.Reasons["workloadWrites.deployments"] != ReasonRadarCeiling {
		t.Fatalf("erin in other = %v reason %q", erin.WorkloadWrites.Deployments, erin.Reasons["workloadWrites.deployments"])
	}
	// frank's own check answers with no decision and an evaluation error.
	// That is not a denial, so the ceiling's refusal and its grant stand.
	frank, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "frank", Groups: nil}, "other")
	if err != nil {
		t.Fatal(err)
	}
	if frank.WorkloadWrites.Deployments || frank.Reasons["workloadWrites.deployments"] != ReasonRadarCeiling || frank.Needs["workloadWrites.deployments"].String() != "operate in other" {
		t.Fatalf("frank in other = %v reason %q needs %v", frank.WorkloadWrites.Deployments, frank.Reasons["workloadWrites.deployments"], frank.Needs)
	}
	erin, err = CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "erin", Groups: nil}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if erin.WorkloadWrites.Deployments || erin.Reasons["workloadWrites.deployments"] != ReasonCheckFailed {
		t.Fatalf("erin in shop = %v reason %q", erin.WorkloadWrites.Deployments, erin.Reasons["workloadWrites.deployments"])
	}
}

func TestUserCapabilitiesRefuseUnsupportedIdentities(t *testing.T) {
	setConstrained(t)
	installReviewServer(t, adminEverywhere, map[string]bool{"patch deployments shop": true})
	caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"system:masters"}})
	if err != nil {
		t.Fatal(err)
	}
	if caps.WorkloadWrites.Deployments || caps.Logs || caps.Reasons["logs"] != ReasonIdentityUnsupported {
		t.Fatalf("masters caps = %+v reasons %v", caps.WorkloadWrites, caps.Reasons)
	}
	ns, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "system:serviceaccount:shop:default", Groups: nil}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if ns.WorkloadWrites.Deployments || ns.Reasons["workloadWrites.deployments"] != ReasonIdentityUnsupported {
		t.Fatalf("service account = %+v reasons %v", ns.WorkloadWrites, ns.Reasons)
	}
}

func TestMergeCapabilityReasonsLeavesTheCachedAnswerAlone(t *testing.T) {
	cached := &Capabilities{Reasons: map[string]AccessReason{"workloadWrites.deployments": ReasonRadarCeiling}}
	merged := *cached
	merged.WorkloadWrites.Deployments = true
	MergeCapabilityReasons(&merged, &NamespaceCapabilities{Reasons: map[string]AccessReason{}})
	if _, ok := merged.Reasons["workloadWrites.deployments"]; ok {
		t.Fatal("an allowed capability keeps no reason")
	}
	if cached.Reasons["workloadWrites.deployments"] != ReasonRadarCeiling {
		t.Fatal("merging a namespace changed the cached cluster-wide reasons")
	}
}

func TestMergeCapabilityReasonsDropsClusterWideReasonsTheNamespaceDoesNotHave(t *testing.T) {
	caps := &Capabilities{Reasons: map[string]AccessReason{"workloadWrites.deployments": ReasonRadarCeiling, "logs": ReasonRadarCeiling}}
	caps.WorkloadWrites.Deployments = true
	MergeCapabilityReasons(caps, &NamespaceCapabilities{})
	if len(caps.Reasons) != 0 {
		t.Fatalf("reasons = %v, want none: the namespace allowed deployments and gave logs no reason", caps.Reasons)
	}
}

// --disable-helm-write turns Helm writes off whatever the ceiling says, and
// that reason wins over naming a grant that wouldn't help.
func TestDisableHelmWriteReasonWinsOverTheCeiling(t *testing.T) {
	setConstrained(t)
	prev := ForceDisableHelmWrite
	ForceDisableHelmWrite = true
	t.Cleanup(func() { ForceDisableHelmWrite = prev })
	installReviewServer(t, adminEverywhere, map[string]bool{})

	caps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, named := caps.Needs["helmWrite"]; caps.HelmWrite || caps.Reasons["helmWrite"] != ReasonRadarDisabled || named {
		t.Fatalf("cluster-wide helmWrite = %v, reason %q, needs %v", caps.HelmWrite, caps.Reasons["helmWrite"], caps.Needs)
	}
	shop, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice", Groups: []string{"devs"}}, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if _, named := shop.Needs["helmWrite"]; shop.HelmWrite || shop.Reasons["helmWrite"] != ReasonRadarDisabled || named {
		t.Fatalf("shop helmWrite = %v, reason %q, needs %v", shop.HelmWrite, shop.Reasons["helmWrite"], shop.Needs)
	}
	merged := &Capabilities{Reasons: caps.Reasons, Needs: caps.Needs}
	MergeCapabilityReasons(merged, shop)
	if merged.Reasons["helmWrite"] != ReasonRadarDisabled {
		t.Fatalf("merged reason = %q", merged.Reasons["helmWrite"])
	}
}
