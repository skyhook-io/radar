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
		{"Sveltos ClusterProfile add", k8s.ResourceChange{Kind: "ClusterProfile", Group: "config.projectsveltos.io", Operation: "add"}, true},
		{"Sveltos Profile add", k8s.ResourceChange{Kind: "Profile", Group: "config.projectsveltos.io", Operation: "add"}, true},
		{"Sveltos ClusterSummary add", k8s.ResourceChange{Kind: "ClusterSummary", Group: "config.projectsveltos.io", Operation: "add"}, true},
		{"SveltosCluster add", k8s.ResourceChange{Kind: "SveltosCluster", Group: "lib.projectsveltos.io", Operation: "add"}, true},
		{"SveltosCluster delete", k8s.ResourceChange{Kind: "SveltosCluster", Group: "lib.projectsveltos.io", Operation: "delete"}, true},
		{"SveltosCluster update with DisplayChanged", k8s.ResourceChange{Kind: "SveltosCluster", Group: "lib.projectsveltos.io", Operation: "update", DisplayChanged: true}, true},
		{"SveltosCluster heartbeat update without diff or DisplayChanged", k8s.ResourceChange{Kind: "SveltosCluster", Group: "lib.projectsveltos.io", Operation: "update"}, false},
		{"non-Sveltos SveltosCluster add", k8s.ResourceChange{Kind: "SveltosCluster", Group: "other.example.io", Operation: "add"}, false},
		{"CAPI Cluster add", k8s.ResourceChange{Kind: "Cluster", Group: "cluster.x-k8s.io", Operation: "add"}, true},
		{"CAPI Cluster delete", k8s.ResourceChange{Kind: "Cluster", Group: "cluster.x-k8s.io", Operation: "delete"}, true},
		{"CAPI Cluster update with DisplayChanged", k8s.ResourceChange{Kind: "Cluster", Group: "cluster.x-k8s.io", Operation: "update", DisplayChanged: true}, true},
		{"CAPI Cluster status update without diff or DisplayChanged", k8s.ResourceChange{Kind: "Cluster", Group: "cluster.x-k8s.io", Operation: "update"}, false},
		{"CNPG Cluster add is not CAPI", k8s.ResourceChange{Kind: "Cluster", Group: "postgresql.cnpg.io", Operation: "add"}, false},
		{"Sveltos ClusterReport add invalidates evidence", k8s.ResourceChange{Kind: "ClusterReport", Group: "config.projectsveltos.io", Operation: "add"}, true},
		{"Sveltos ClusterConfiguration add invalidates evidence", k8s.ResourceChange{Kind: "ClusterConfiguration", Group: "config.projectsveltos.io", Operation: "add"}, true},
		{"non-Sveltos Profile add", k8s.ResourceChange{Kind: "Profile", Group: "other.example.io", Operation: "add"}, false},
		{"Sveltos update with DisplayChanged (e.g. lastAppliedTime)", k8s.ResourceChange{Kind: "ClusterSummary", Group: "config.projectsveltos.io", Operation: "update", DisplayChanged: true}, true},
		{"Sveltos update without diff or DisplayChanged", k8s.ResourceChange{Kind: "ClusterSummary", Group: "config.projectsveltos.io", Operation: "update"}, false},
		{"kustomize.config.k8s.io is not Flux", k8s.ResourceChange{Kind: "Kustomization", Group: "kustomize.config.k8s.io", Operation: "add"}, false},
		{"ConfigMap add", k8s.ResourceChange{Kind: "ConfigMap", Operation: "add"}, false},
		{"GitOps update without a diff", k8s.ResourceChange{Kind: "Kustomization", Group: "kustomize.toolkit.fluxcd.io", Operation: "update"}, false},
		{"update with a diff", k8s.ResourceChange{Kind: "Deployment", Operation: "update", Diff: &k8s.DiffInfo{}}, true},
		{"claim update without a diff", k8s.ResourceChange{Kind: "PersistentVolumeClaim", Operation: "update"}, true},
		{"volume update without a diff", k8s.ResourceChange{Kind: "PersistentVolume", Operation: "update"}, true},
		{"ConfigMap update without a diff", k8s.ResourceChange{Kind: "ConfigMap", Operation: "update"}, false},
		{"delete", k8s.ResourceChange{Kind: "ConfigMap", Operation: "delete"}, true},
		{"Pod add", k8s.ResourceChange{Kind: "Pod", Operation: "add"}, true},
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

func TestSveltosDeliveryFramesAreGatedPerClient(t *testing.T) {
	b := &SSEBroadcaster{clients: map[chan SSEEvent]ClientInfo{}}
	allowed := make(chan SSEEvent, 4)
	denied := make(chan SSEEvent, 4)
	otherNS := make(chan SSEEvent, 4)
	canReadSveltos := func(group, resource, namespace, verb string) bool {
		return group == "config.projectsveltos.io" && (resource == "clusterprofiles" || resource == "clustersummaries")
	}
	b.clients[allowed] = ClientInfo{Authorize: canReadSveltos}
	b.clients[denied] = ClientInfo{Authorize: func(string, string, string, string) bool { return false }}
	b.clients[otherNS] = ClientInfo{Namespaces: []string{"other"}, Authorize: canReadSveltos}

	cases := []k8s.ResourceChange{
		{Kind: "ClusterProfile", Name: "edge", Operation: "add", Group: "config.projectsveltos.io", Resource: "clusterprofiles"},
		{Kind: "ClusterSummary", Namespace: "fleet", Name: "edge-spoke-a", Operation: "add", Group: "config.projectsveltos.io", Resource: "clustersummaries"},
		{Kind: "ClusterSummary", Namespace: "fleet", Name: "edge-spoke-a", Operation: "update", Group: "config.projectsveltos.io", Resource: "clustersummaries", DisplayChanged: true},
	}
	for _, change := range cases {
		if !streamsChangeFrame(change) {
			t.Fatalf("expected Sveltos delivery change to stream: %+v", change)
		}
		b.broadcastResourceChange(SSEEvent{Event: "k8s_event", Data: resourceChangeEventData(change, change.Group)}, change.Namespace, change.Group, change.Resource, change.Kind)
	}

	for i := range cases {
		select {
		case <-allowed:
		case <-time.After(time.Second):
			t.Fatalf("allowed client missed frame %d (%+v)", i, cases[i])
		}
	}
	select {
	case ev := <-denied:
		t.Fatalf("denied client received %+v", ev)
	default:
	}
	// Cluster-scoped ClusterProfile add reaches otherNS (it has RBAC for clusterprofiles),
	// while namespaced ClusterSummary frames in "fleet" must not leak to a client pinned to "other".
	var otherEvents []SSEEvent
	for {
		select {
		case ev := <-otherNS:
			otherEvents = append(otherEvents, ev)
		default:
			goto done
		}
	}
done:
	if len(otherEvents) != 1 {
		t.Fatalf("otherNS client received %d events (%+v), want only the cluster-scoped ClusterProfile add", len(otherEvents), otherEvents)
	}
}

func TestCAPIClusterStatusDiffOmitsDisplayChanged(t *testing.T) {
	statusDiff := &k8s.DiffInfo{
		Fields:  []k8s.FieldChange{{Path: "status.conditions[Ready]", OldValue: "False", NewValue: "True"}},
		Summary: "status.conditions[Ready] changed",
	}
	statusFrame := resourceChangeEventData(k8s.ResourceChange{
		Kind:           "Cluster",
		Group:          "cluster.x-k8s.io",
		Namespace:      "fleet",
		Name:           "capi-a",
		Operation:      "update",
		Diff:           statusDiff,
		DisplayChanged: false,
	}, "cluster.x-k8s.io")
	if statusFrame["diff"] == nil {
		t.Fatalf("expected non-nil diff on CAPI status frame: %+v", statusFrame)
	}
	if _, hasNotify := statusFrame["displayChanged"]; hasNotify {
		t.Fatalf("CAPI status-only frame with non-nil diff must not set displayChanged: %+v", statusFrame)
	}

	pauseFrame := resourceChangeEventData(k8s.ResourceChange{
		Kind:           "Cluster",
		Group:          "cluster.x-k8s.io",
		Namespace:      "fleet",
		Name:           "capi-a",
		Operation:      "update",
		Diff:           statusDiff,
		DisplayChanged: true,
	}, "cluster.x-k8s.io")
	if got, _ := pauseFrame["displayChanged"].(bool); !got {
		t.Fatalf("CAPI label/pause frame with non-nil diff must set displayChanged=true: %+v", pauseFrame)
	}
}

func TestSveltosClusterReportFrameOmitsDiffContent(t *testing.T) {
	frame := resourceChangeEventData(k8s.ResourceChange{
		Kind:      "ClusterReport",
		Group:     "config.projectsveltos.io",
		Namespace: "fleet",
		Name:      "team-quotas--sveltos--spoke-a",
		Operation: "update",
		Diff: &k8s.DiffInfo{
			Fields:  []k8s.FieldChange{{Path: "status.resourceReports[0].message", OldValue: "a", NewValue: "b"}},
			Summary: "details changed",
		},
	}, "config.projectsveltos.io")
	if _, hasDiff := frame["diff"]; hasDiff {
		t.Fatalf("ClusterReport SSE frame must name object only and omit diff content: %+v", frame)
	}
	if frame["kind"] != "ClusterReport" || frame["namespace"] != "fleet" || frame["name"] != "team-quotas--sveltos--spoke-a" {
		t.Fatalf("ClusterReport SSE frame missing identity: %+v", frame)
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
