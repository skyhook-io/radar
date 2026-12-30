package trace

import (
	"context"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/probe"
)

// A pod in remote cluster mode has KUBERNETES_SERVICE_HOST set by its own
// cluster, but Pod IPs and ClusterIPs of the cluster it reads are not on its
// network.
func TestDetectVantageByMode(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Run("pod reading its own cluster", func(t *testing.T) {
		t.Cleanup(k8s.SetTestLocalMode())
		if got := detectVantage(); got != probe.VantageInCluster {
			t.Fatalf("vantage = %q, want in-cluster", got)
		}
	})
	t.Run("remote cluster mode", func(t *testing.T) {
		t.Cleanup(k8s.SetTestRemoteMode())
		if got := detectVantage(); got != probe.VantageLocal {
			t.Fatalf("vantage = %q, want local", got)
		}
	})
}

func TestRemoteTargetOnPodNetwork(t *testing.T) {
	ctx := context.Background()
	targets := map[string]bool{
		"db.other.svc.cluster.local": true,
		"db.other.svc":               true,
		"db":                         true,
		"10.96.0.12":                 true,
		"fd00::12":                   true,
		"203.0.113.9":                false,
	}
	t.Run("remote", func(t *testing.T) {
		t.Cleanup(k8s.SetTestRemoteMode())
		for host, want := range targets {
			if got := remoteTargetOnPodNetwork(ctx, host); got != want {
				t.Errorf("%s: on pod network = %t, want %t", host, got, want)
			}
		}
	})
	t.Run("local", func(t *testing.T) {
		t.Cleanup(k8s.SetTestLocalMode())
		for host := range targets {
			if remoteTargetOnPodNetwork(ctx, host) {
				t.Errorf("%s: skipped outside remote cluster mode", host)
			}
		}
	})
}

// The skip must come before any dial: a private Gateway address or a cluster
// alias would otherwise answer from the pod's own cluster as a false success.
func TestRemoteClusterSkipsPodNetworkTargets(t *testing.T) {
	t.Cleanup(k8s.SetTestRemoteMode())
	ctx := context.Background()

	gw := probeGateway(ctx, &Hop{Config: &HopConfig{
		Addresses: []string{"10.0.0.5"},
		Listeners: []GatewayListener{{Name: "http", Port: 80, Protocol: "HTTP"}},
	}}, probe.VantageLocal, "/")
	alias := probeExternalName(ctx, &Hop{Resource: ResourceRef{Name: "db.other.svc.cluster.local"}}, probe.VantageLocal, "/")
	ing := probeIngress(ctx, &Hop{Config: &HopConfig{Hostnames: []string{"api.internal.svc"}}}, probe.VantageLocal, "/")
	for name, results := range map[string][]probe.Result{"gateway": gw, "external name": alias, "ingress": ing} {
		if len(results) != 1 || results[0].OK || !results[0].Skipped {
			t.Errorf("%s: results = %+v, want one skip", name, results)
		}
	}
}
