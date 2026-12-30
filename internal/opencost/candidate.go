package opencost

import (
	"context"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
)

type kubecostTarget struct {
	lifetime    context.Context
	handles     *portforward.Handles
	cache       *k8s.ResourceCache
	forwards    *portforward.Manager
	contextName string
	inCluster   bool
}

func captureKubecostTarget() kubecostTarget {
	return kubecostTargetFor(k8s.Current(), k8s.IsInCluster())
}

func kubecostTargetFor(conn *k8s.Connection, inCluster bool) kubecostTarget {
	return kubecostTarget{
		cache:       conn.ResourceCache(),
		forwards:    conn.PortForwards(),
		contextName: conn.ContextName(),
		inCluster:   inCluster,
	}
}

// PrepareCandidateFor expects a normalized cost source. It returns no probe
// and no error for OpenCost metrics or Automatic without explicit settings.
// Offline profile saves may defer ErrKubecostClusterID until reconnect.
// It captures discovery and transport before releasing the cluster
// configuration lock. The returned probe uses only the captured client and
// config, so a context switch cannot redirect it.
func PrepareCandidateFor(conn *k8s.Connection, inCluster bool, config ManagerConfig) (func(context.Context) error, error) {
	if config.Source == SourcePrometheus || config.Source == SourceAuto && !hasExplicitKubecostConfig(config) {
		return nil, nil
	}
	if pkgopencost.APIKeyRequiresURL(config.URL, config.APIKey) {
		return nil, pkgopencost.ErrAPIKeyRequiresURL
	}
	target := kubecostTargetFor(conn, inCluster)
	if err := validateKubecostConfigContext(config, target.contextName); err != nil {
		return nil, err
	}
	clusterID, err := resolveKubecostClusterIDFrom(target.cache, config.ClusterID)
	if err != nil {
		return nil, err
	}
	if config.URL != "" {
		return func(ctx context.Context) error {
			_, _, err := probeKubecostURL(ctx, config.URL, config.APIKey, clusterID)
			return err
		}, nil
	}
	aggregator, err := discoverKubecostAggregatorFrom(target.cache)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		const owner = "cost-candidate"
		connection, err := connectDiscoveredKubecost(ctx, config, clusterID, aggregator, owner, target)
		connection.lease.stop()
		return err
	}, nil
}
