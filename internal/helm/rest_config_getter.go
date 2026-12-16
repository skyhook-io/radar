package helm

import (
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Reopening kubeconfig here could retarget a Helm action after its connection
// was captured. Discovery and mapping use the same config as release storage.
type restConfigGetter struct {
	config    *rest.Config
	namespace string
	user      *pkgauth.User
	// bindRefusals ties the user's requests to the serving request's record
	// of Radar's refusals: Helm sends them without that request's context.
	bindRefusals func(*rest.Config) *rest.Config

	mu        sync.Mutex
	discovery discovery.CachedDiscoveryInterface
	mapper    meta.RESTMapper
}

func newRESTConfigGetter(cfg *rest.Config, namespace string, user *pkgauth.User) *restConfigGetter {
	if user != nil {
		// Copy so a future Helm/middleware mutation can't bleed into a
		// different user's request via the captured slices.
		u := *user
		u.Groups = append([]string(nil), user.Groups...)
		user = &u
	}
	return &restConfigGetter{
		config:    cfg,
		namespace: namespace,
		user:      user,
	}
}

func (g *restConfigGetter) ToRESTConfig() (*rest.Config, error) {
	if g.config == nil {
		return nil, fmt.Errorf("no in-cluster rest config available")
	}
	if g.user != nil {
		cfg := k8s.UserRESTConfig(g.config, g.user)
		if g.bindRefusals != nil {
			cfg = g.bindRefusals(cfg)
		}
		return cfg, nil
	}
	return rest.CopyConfig(g.config), nil
}

func (g *restConfigGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.discovery != nil {
		return g.discovery, nil
	}
	cfg, err := g.ToRESTConfig()
	if err != nil {
		return nil, err
	}
	// Match kubectl's QPS/Burst defaults (50/100). The client-go default
	// (5/10) is too low for Helm operations that walk many resources.
	cfg.QPS = 50
	cfg.Burst = 100
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	g.discovery = memory.NewMemCacheClient(dc)
	return g.discovery, nil
}

func (g *restConfigGetter) ToRESTMapper() (meta.RESTMapper, error) {
	// ToDiscoveryClient does its own locking; calling it under g.mu would
	// deadlock since sync.Mutex is non-reentrant. Take the discovery
	// client first (idempotent), then lock for the mapper cache.
	dc, err := g.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.mapper != nil {
		return g.mapper, nil
	}
	deferred := restmapper.NewDeferredDiscoveryRESTMapper(dc)
	g.mapper = restmapper.NewShortcutExpander(deferred, dc, func(string) {})
	return g.mapper, nil
}

func (g *restConfigGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	// Helm calls Namespace() on this loader (in EnvSettings + the kube
	// client) to resolve the default namespace. We have no real kubeconfig
	// to surface, so return an empty Config with just the namespace
	// override.
	return clientcmd.NewDefaultClientConfig(
		clientcmdapi.Config{},
		&clientcmd.ConfigOverrides{
			Context: clientcmdapi.Context{Namespace: g.namespace},
		},
	)
}
