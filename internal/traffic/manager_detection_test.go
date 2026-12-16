package traffic

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestDetectCNI(t *testing.T) {
	tests := []struct {
		name       string
		daemonSets []string
		want       string
	}{
		{name: "RKE2 Canal", daemonSets: []string{"rke2-canal"}, want: "canal"},
		{name: "plain Canal", daemonSets: []string{"canal"}, want: "canal"},
		{name: "Canal before Calico and Flannel", daemonSets: []string{"calico-node", "kube-flannel-ds", "rke2-canal"}, want: "canal"},
		{name: "Cilium before Canal", daemonSets: []string{"cilium", "rke2-canal"}, want: "cilium"},
		{name: "Calico remains Calico", daemonSets: []string{"calico-node"}, want: "calico"},
		{name: "Calico installed by the Tigera operator", daemonSets: []string{"calico-system/calico-node"}, want: "calico"},
		{name: "Canal before operator Calico", daemonSets: []string{"calico-system/calico-node", "rke2-canal"}, want: "canal"},
		{name: "Flannel remains Flannel", daemonSets: []string{"kube-flannel-ds"}, want: "flannel"},
		{name: "Flannel from the upstream manifest", daemonSets: []string{"kube-flannel/kube-flannel-ds"}, want: "flannel"},
		{name: "calico-node in an unrelated namespace", daemonSets: []string{"default/calico-node"}, want: "unknown"},
		{name: "prefix does not match", daemonSets: []string{"rke2-canal-old"}, want: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objects := make([]runtime.Object, 0, len(tt.daemonSets))
			for _, ref := range tt.daemonSets {
				namespace, name, found := strings.Cut(ref, "/")
				if !found {
					namespace, name = "kube-system", ref
				}
				objects = append(objects, &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
			}
			m := &Manager{k8sClient: fake.NewSimpleClientset(objects...)}
			got, _ := m.detectCNI(context.Background(), "generic")
			if got != tt.want {
				t.Fatalf("detectCNI() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDetectClusterInfoFallsBackToRKE2ServerVersion(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{GitVersion: "v1.31.7+rke2r1"}
	client.PrependReactor("list", "nodes", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("denied"))
	})

	info, err := (&Manager{k8sClient: client}).detectClusterInfo(context.Background())
	if err != nil {
		t.Fatalf("detectClusterInfo() error = %v", err)
	}
	if info.Platform != "rke2" {
		t.Errorf("platform = %q, want rke2", info.Platform)
	}
}

func TestDetectClusterInfoPrefersNKPOverNodeProvider(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker-1"}, Spec: corev1.NodeSpec{ProviderID: "aws:///us-east-1a/i-0123"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kommander-flux"}},
	)

	info, err := (&Manager{k8sClient: client}).detectClusterInfo(context.Background())
	if err != nil {
		t.Fatalf("detectClusterInfo() error = %v", err)
	}
	if info.Platform != "nkp" {
		t.Errorf("platform = %q, want nkp", info.Platform)
	}
}

func TestGenerateRecommendationForCanal(t *testing.T) {
	recommendation := (&Manager{}).generateRecommendation(&ClusterInfo{CNI: "canal"}, nil)
	if recommendation == nil {
		t.Fatal("generateRecommendation() = nil")
	}
	if recommendation.Name != "beyla" {
		t.Errorf("name = %q, want beyla", recommendation.Name)
	}
	if !strings.Contains(recommendation.Reason, "Canal") {
		t.Errorf("reason = %q, want Canal-specific guidance", recommendation.Reason)
	}
}

// Every plugin Radar can't read gets Beyla, never Caretta, and the install turns
// on the network metrics the map needs: they are off in Beyla's defaults, and an
// install without them ends in an empty map.
func TestGenerateRecommendationFallsBackToBeylaWithNetworkMetrics(t *testing.T) {
	for _, cni := range []string{"gke-native", "canal", "flannel", "vpc-cni", "azure-cni", "unknown", "something-new"} {
		t.Run(cni, func(t *testing.T) {
			rec := (&Manager{}).generateRecommendation(&ClusterInfo{CNI: cni}, nil)
			if rec == nil || rec.Name != "beyla" || rec.HelmChart == nil || rec.HelmChart.ChartName != "beyla" {
				t.Fatalf("recommendation = %+v, want the Beyla chart", rec)
			}
			if !strings.Contains(rec.Reason, "The simplest source to add is Grafana Beyla") || rec.DocsURL != beylaDocsURL {
				t.Errorf("reason = %q, docs = %q, want the short Beyla pitch and the Beyla docs", rec.Reason, rec.DocsURL)
			}
			values := rec.HelmChart.DefaultValues
			env, _ := values["env"].(map[string]any)
			if env["OTEL_EBPF_METRICS_FEATURES"] != "application,network" {
				t.Errorf("env = %v, want the network metrics feature on", env)
			}
			data, _ := values["config"].(map[string]any)["data"].(map[string]any)
			if network, _ := data["network"].(map[string]any); network["enable"] != true {
				t.Errorf("config.data = %v, want network.enable", data)
			}
		})
	}
}

func TestDetectSources_ReportsRKE2CanalWithoutRecommendingOverAvailableCaretta(t *testing.T) {
	client := fake.NewSimpleClientset(
		&corev1.Node{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.31.7+rke2r1"}}},
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "rke2-canal", Namespace: "kube-system"}},
	)
	m := &Manager{
		k8sClient: client,
		sources: map[string]TrafficSource{
			"caretta": &stubSource{name: "caretta", result: &DetectionResult{Available: true, Present: true}},
		},
	}

	response, err := m.DetectSources(context.Background())
	if err != nil {
		t.Fatalf("DetectSources() error = %v", err)
	}
	if response.Cluster.Platform != "rke2" {
		t.Errorf("platform = %q, want rke2", response.Cluster.Platform)
	}
	if response.Cluster.CNI != "canal" {
		t.Errorf("CNI = %q, want canal", response.Cluster.CNI)
	}
	if response.Recommended != nil {
		t.Errorf("available Caretta must suppress recommendations, got %#v", response.Recommended)
	}
}

// Once Beyla is installed but unusable, its detected entry is the answer: a card
// offering to install it again would send the user in a circle. A running Alloy
// makes the same entry, but most Alloy installs carry no Beyla, so it keeps the
// card.
func TestGenerateRecommendationOmitsBeylaOnlyWhenBeylaItselfIsInstalled(t *testing.T) {
	unusable := []SourceStatus{{Name: "beyla", Status: "not_found", Message: "Prometheus holds no Beyla metrics"}}
	installed := &Manager{sources: map[string]TrafficSource{"beyla": &BeylaSource{installed: true}}}
	alloyOnly := &Manager{sources: map[string]TrafficSource{"beyla": &BeylaSource{}}}
	for _, cni := range []string{"gke-native", "flannel", "unknown"} {
		if rec := installed.generateRecommendation(&ClusterInfo{CNI: cni}, unusable); rec != nil {
			t.Errorf("%s with Beyla installed: recommendation = %+v, want none", cni, rec)
		}
		if rec := alloyOnly.generateRecommendation(&ClusterInfo{CNI: cni}, unusable); rec == nil || rec.Name != "beyla" {
			t.Errorf("%s with only Alloy running: recommendation = %+v, want beyla", cni, rec)
		}
	}
	if rec := installed.generateRecommendation(&ClusterInfo{CNI: "cilium"}, unusable); rec == nil || rec.Name != "hubble" {
		t.Errorf("cilium: recommendation = %+v, want hubble: an unusable Beyla says nothing about Hubble", rec)
	}
}
