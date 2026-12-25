package audit

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func npTestPodTemplate(podLabels map[string]string, hostNetwork bool) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: podLabels},
		Spec:       corev1.PodSpec{HostNetwork: hostNetwork},
	}
}

func npTestDeployment(namespace, name string, podLabels map[string]string, hostNetwork bool) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       appsv1.DeploymentSpec{Template: npTestPodTemplate(podLabels, hostNetwork)},
	}
}

func npTestStatefulSet(namespace, name string, podLabels map[string]string, hostNetwork bool) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       appsv1.StatefulSetSpec{Template: npTestPodTemplate(podLabels, hostNetwork)},
	}
}

func npTestDaemonSet(namespace, name string, podLabels map[string]string, hostNetwork bool) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       appsv1.DaemonSetSpec{Template: npTestPodTemplate(podLabels, hostNetwork)},
	}
}

func npTestPolicy(namespace string, matchLabels map[string]string) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "policy"},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: matchLabels},
		},
	}
}

func TestCheckNetworkPolicyMissing(t *testing.T) {
	deployments := []*appsv1.Deployment{
		npTestDeployment("shop", "web", map[string]string{"app": "web"}, false),
		npTestDeployment("shop", "api", map[string]string{"app": "api"}, false),
		npTestDeployment("open", "open-web", map[string]string{"app": "open-web"}, false),
		npTestDeployment("shop", "host", map[string]string{"app": "host"}, true),
	}
	statefulSets := []*appsv1.StatefulSet{
		npTestStatefulSet("shop", "db", map[string]string{"app": "db", "tier": "data"}, false),
	}
	daemonSets := []*appsv1.DaemonSet{
		npTestDaemonSet("shop", "agent", map[string]string{"app": "agent"}, true),
		npTestDaemonSet("shop", "daemon", map[string]string{"app": "daemon"}, false),
	}
	policies := []*networkingv1.NetworkPolicy{
		npTestPolicy("shop", map[string]string{"app": "web"}),
		npTestPolicy("shop", map[string]string{"app": "db", "tier": "data"}),
		npTestPolicy("other", map[string]string{"app": "api"}),
		npTestPolicy("open", nil), // an empty podSelector selects every pod in its namespace
	}
	tracker := newEvalTracker()

	findings := checkNetworkPolicyMissing(tracker, deployments, statefulSets, daemonSets, policies, true, nil)
	if len(findings) != 2 {
		t.Fatalf("got %d findings: %+v, want 2", len(findings), findings)
	}
	got := make(map[string]Finding, len(findings))
	for _, finding := range findings {
		if finding.CheckID != "networkPolicyMissing" || finding.Category != CategorySecurity || finding.Severity != SeverityWarning {
			t.Errorf("finding = %+v, want a warning security finding for networkPolicyMissing", finding)
		}
		if !strings.Contains(finding.Message, finding.Namespace) {
			t.Errorf("message %q should name the finding namespace %q", finding.Message, finding.Namespace)
		}
		got[finding.Kind+"/"+finding.Namespace+"/"+finding.Name] = finding
	}
	if _, ok := got["Deployment/shop/api"]; !ok {
		t.Errorf("missing uncovered Deployment shop/api in %v", got)
	}
	if _, ok := got["DaemonSet/shop/daemon"]; !ok {
		t.Errorf("missing uncovered DaemonSet shop/daemon in %v", got)
	}
	for _, skipped := range []string{"Deployment/shop/host", "DaemonSet/shop/agent"} {
		if _, ok := got[skipped]; ok {
			t.Errorf("hostNetwork workload %s should be skipped", skipped)
		}
	}
	for _, covered := range []string{"Deployment/shop/web", "Deployment/open/open-web", "StatefulSet/shop/db"} {
		if _, ok := got[covered]; ok {
			t.Errorf("%s is selected by a policy in its namespace, got a finding", covered)
		}
	}
	if tracker.counts["networkPolicyMissing"]["shop"] != 4 {
		t.Errorf("shop evaluated = %d, want 4 (web, api, db, daemon; hostNetwork skipped)", tracker.counts["networkPolicyMissing"]["shop"])
	}
	if tracker.counts["networkPolicyMissing"]["open"] != 1 {
		t.Errorf("open evaluated = %d, want 1", tracker.counts["networkPolicyMissing"]["open"])
	}
}

func TestCheckNetworkPolicyMissingSkipsUnknownNamespaces(t *testing.T) {
	deployments := []*appsv1.Deployment{
		npTestDeployment("known", "web", map[string]string{"app": "web"}, false),
		npTestDeployment("unknown", "api", map[string]string{"app": "api"}, false),
		npTestDeployment("unknown", "host", map[string]string{"app": "host"}, true),
	}
	tracker := newEvalTracker()
	findings := checkNetworkPolicyMissing(tracker, deployments, nil, nil, nil, false, map[string]bool{"known": true})
	if len(findings) != 1 || findings[0].Namespace != "known" || findings[0].Name != "web" {
		t.Fatalf("findings = %+v, want only the workload in the authoritative namespace", findings)
	}
	if tracker.counts["networkPolicyMissing"]["known"] != 1 {
		t.Fatalf("known evaluated = %d, want 1", tracker.counts["networkPolicyMissing"]["known"])
	}
	if tracker.counts["networkPolicyMissing"]["unknown"] != 0 {
		t.Fatalf("unknown namespace was evaluated: %v", tracker.counts["networkPolicyMissing"])
	}
	if !strings.Contains(strings.Join(tracker.missingInputs, ","), "networkpolicies") {
		t.Fatalf("missingInputs = %v, want networkpolicies", tracker.missingInputs)
	}
}

func TestRunChecksReportsMissingNetworkPolicyInput(t *testing.T) {
	results := RunChecks(&CheckInput{})
	for _, input := range results.MissingInputs {
		if input == "networkpolicies" {
			return
		}
	}
	t.Fatalf("missingInputs = %v, want networkpolicies", results.MissingInputs)
}

func TestRunChecksSkipsUnauthorizedNetworkPolicyInventory(t *testing.T) {
	input := &CheckInput{
		Deployments:                          []*appsv1.Deployment{npTestDeployment("shop", "api", map[string]string{"app": "api"}, false)},
		NetworkPolicies:                      []*networkingv1.NetworkPolicy{},
		NetworkPolicyAuthoritativeNamespaces: map[string]bool{},
	}
	results := RunChecks(input)
	if _, ok := results.CheckCounts["networkPolicyMissing"]; ok {
		t.Fatal("unreadable policy inventory produced a passing or failing count")
	}
	for _, finding := range results.Findings {
		if finding.CheckID == "networkPolicyMissing" {
			t.Fatalf("unreadable policy inventory produced a finding: %+v", finding)
		}
	}
	foundMissing := false
	for _, missing := range results.MissingInputs {
		if missing == "networkpolicies" {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("missingInputs = %v, want networkpolicies", results.MissingInputs)
	}
}

func TestNetworkPolicyMissingIsRegisteredAsSecurity(t *testing.T) {
	meta, ok := CheckRegistry["networkPolicyMissing"]
	if !ok {
		t.Fatal("networkPolicyMissing is not in CheckRegistry")
	}
	if meta.Category != CategorySecurity {
		t.Errorf("category = %q, want %q", meta.Category, CategorySecurity)
	}
}
