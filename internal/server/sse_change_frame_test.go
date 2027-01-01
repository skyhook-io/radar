package server

import (
	"slices"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestStreamsChangeFrame(t *testing.T) {
	cases := []struct {
		name   string
		change k8s.ResourceChange
		want   bool
	}{
		{"Argo Application add", k8s.ResourceChange{Kind: "Application", Group: "argoproj.io", Operation: "add"}, true},
		{"Flux Kustomization add", k8s.ResourceChange{Kind: "Kustomization", Group: "kustomize.toolkit.fluxcd.io", Operation: "add"}, true},
		{"Flux HelmRelease add", k8s.ResourceChange{Kind: "HelmRelease", Group: "helm.toolkit.fluxcd.io", Operation: "add"}, true},
		{"Flux GitRepository add", k8s.ResourceChange{Kind: "GitRepository", Group: "source.toolkit.fluxcd.io", Operation: "add"}, true},
		{"Flux Alert add", k8s.ResourceChange{Kind: "Alert", Group: "notification.toolkit.fluxcd.io", Operation: "add"}, true},
		{"kustomize.config.k8s.io is not Flux", k8s.ResourceChange{Kind: "Kustomization", Group: "kustomize.config.k8s.io", Operation: "add"}, false},
		{"ConfigMap add", k8s.ResourceChange{Kind: "ConfigMap", Operation: "add"}, false},
		{"Sveltos retry without a diff", k8s.ResourceChange{Kind: "ClusterSummary", Group: "config.projectsveltos.io", Resource: "clustersummaries", Operation: "update"}, false},
		{"Cluster API cluster add", k8s.ResourceChange{Kind: "Cluster", Group: "cluster.x-k8s.io", Resource: "clusters", Operation: "add"}, true},
		{"CloudNativePG cluster add", k8s.ResourceChange{Kind: "Cluster", Group: "postgresql.cnpg.io", Resource: "clusters", Operation: "add"}, false},
		{"Sveltos summary created", k8s.ResourceChange{Kind: "ClusterSummary", Group: "config.projectsveltos.io", Resource: "clustersummaries", Operation: "add"}, true},
		{"unrelated profile", k8s.ResourceChange{Kind: "Profile", Group: "example.org", Resource: "profiles", Operation: "add"}, false},
		{"GitOps update without a diff", k8s.ResourceChange{Kind: "Kustomization", Group: "kustomize.toolkit.fluxcd.io", Operation: "update"}, false},
		{"update with a diff", k8s.ResourceChange{Kind: "Deployment", Operation: "update", Diff: &k8s.DiffInfo{}}, true},
		{"claim update without a diff", k8s.ResourceChange{Kind: "PersistentVolumeClaim", Operation: "update"}, true},
		{"volume update without a diff", k8s.ResourceChange{Kind: "PersistentVolume", Operation: "update"}, true},
		{"ConfigMap update without a diff", k8s.ResourceChange{Kind: "ConfigMap", Operation: "update"}, false},
		{"delete", k8s.ResourceChange{Kind: "ConfigMap", Operation: "delete"}, true},
		{"Pod add", k8s.ResourceChange{Kind: "Pod", Operation: "add"}, true},
		{"VPA add", k8s.ResourceChange{Kind: "VerticalPodAutoscaler", Group: "autoscaling.k8s.io", Operation: "add"}, true},
		{"foreign VPA add", k8s.ResourceChange{Kind: "VerticalPodAutoscaler", Group: "example.com", Operation: "add"}, false},
		{"Event", k8s.ResourceChange{Kind: "Event", Operation: "update"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := streamsChangeFrame(tc.change); got != tc.want {
				t.Fatalf("streamsChangeFrame(%+v) = %v, want %v", tc.change, got, tc.want)
			}
		})
	}
}

// A GitOps add frame still goes through the per-client gate: a user who can't
// read Kustomizations in the namespace never receives it.
func TestGitOpsAddFrameIsGatedPerClient(t *testing.T) {
	b := &SSEBroadcaster{clients: map[chan SSEEvent]ClientInfo{}}
	allowed := make(chan SSEEvent, 1)
	denied := make(chan SSEEvent, 1)
	otherNS := make(chan SSEEvent, 1)
	canReadKustomizations := func(group, resource, namespace, verb string) bool {
		return group == "kustomize.toolkit.fluxcd.io" && resource == "kustomizations"
	}
	b.clients[allowed] = ClientInfo{Authorize: canReadKustomizations}
	b.clients[denied] = ClientInfo{Authorize: func(string, string, string, string) bool { return false }}
	b.clients[otherNS] = ClientInfo{Namespaces: []string{"other"}, Authorize: canReadKustomizations}

	change := k8s.ResourceChange{Kind: "Kustomization", Namespace: "apps", Name: "web", Operation: "add", Group: "kustomize.toolkit.fluxcd.io", Resource: "kustomizations"}
	if !streamsChangeFrame(change) {
		t.Fatal("a Kustomization add should stream")
	}
	b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: resourceChangeEventData(change, change.Group)}, change.Namespace, change.Group, change.Resource, change.Kind)

	select {
	case <-allowed:
	case <-time.After(time.Second):
		t.Fatal("a client that can read Kustomizations did not receive the add")
	}
	for name, ch := range map[string]chan SSEEvent{"denied": denied, "other namespace": otherNS} {
		select {
		case ev := <-ch:
			t.Fatalf("%s client received %+v", name, ev)
		default:
		}
	}
}

func TestVPAAddFrameIsGatedPerClient(t *testing.T) {
	b := &SSEBroadcaster{clients: map[chan SSEEvent]ClientInfo{}}
	allowed := make(chan SSEEvent, 1)
	denied := make(chan SSEEvent, 1)
	otherNS := make(chan SSEEvent, 1)
	canReadVPAs := func(group, resource, namespace, verb string) bool {
		return group == "autoscaling.k8s.io" && resource == "verticalpodautoscalers"
	}
	b.clients[allowed] = ClientInfo{Authorize: canReadVPAs}
	b.clients[denied] = ClientInfo{Authorize: func(string, string, string, string) bool { return false }}
	b.clients[otherNS] = ClientInfo{Namespaces: []string{"other"}, Authorize: canReadVPAs}

	change := k8s.ResourceChange{Kind: "VerticalPodAutoscaler", Namespace: "shop", Name: "web-vpa", Operation: "add", Group: "autoscaling.k8s.io", Resource: "verticalpodautoscalers"}
	if !streamsChangeFrame(change) {
		t.Fatal("a VerticalPodAutoscaler add should stream")
	}
	b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: resourceChangeEventData(change, change.Group)}, change.Namespace, change.Group, change.Resource, change.Kind)

	select {
	case <-allowed:
	case <-time.After(time.Second):
		t.Fatal("a client that can read VerticalPodAutoscalers did not receive the add")
	}
	for name, ch := range map[string]chan SSEEvent{"denied": denied, "other namespace": otherNS} {
		select {
		case ev := <-ch:
			t.Fatalf("%s client received %+v", name, ev)
		default:
		}
	}
}

// Claim and volume updates stream without a diff, and still only to clients
// that can list the kind there.
func TestStorageUpdateFramesAreGatedPerClient(t *testing.T) {
	reads := func(resources ...string) func(group, resource, namespace, verb string) bool {
		return func(group, resource, _, verb string) bool {
			return group == "" && verb == "list" && slices.Contains(resources, resource)
		}
	}
	claim := k8s.ResourceChange{Kind: "PersistentVolumeClaim", Namespace: "apps", Name: "data", Operation: "update", Resource: "persistentvolumeclaims"}
	volume := k8s.ResourceChange{Kind: "PersistentVolume", Name: "pv-1", Operation: "update", Resource: "persistentvolumes"}
	cases := []struct {
		name   string
		client ClientInfo
		want   []string
	}{
		{"reads both", ClientInfo{Authorize: reads("persistentvolumeclaims", "persistentvolumes")}, []string{"data", "pv-1"}},
		{"reads claims in the namespace but not volumes", ClientInfo{Namespaces: []string{"apps"}, Authorize: reads("persistentvolumeclaims")}, []string{"data"}},
		{"reads claims in another namespace", ClientInfo{Namespaces: []string{"other"}, Authorize: reads("persistentvolumeclaims")}, nil},
		{"reads neither", ClientInfo{Authorize: reads("pods")}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frames := make(chan SSEEvent, 2)
			b := &SSEBroadcaster{clients: map[chan SSEEvent]ClientInfo{frames: tc.client}}
			for _, change := range []k8s.ResourceChange{claim, volume} {
				if streamsChangeFrame(change) {
					b.broadcastResourceChange(SSEEvent{Event: change.Name}, change.Namespace, "", change.Resource, change.Kind)
				}
			}
			close(frames)
			var got []string
			for frame := range frames {
				got = append(got, frame.Event)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("frames sent for %v, want %v", got, tc.want)
			}
		})
	}
}
