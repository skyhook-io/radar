package argocd

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

// argocd-server.<ns>.svc read from the remote cluster resolves in the
// cluster Radar's pod runs in, where another Argo CD may answer. Remote
// discovery must not look the name up at all.
func TestDiscoverDirectProbeByMode(t *testing.T) {
	portforward.SetAutoDisabled(true)
	t.Cleanup(func() { portforward.SetAutoDisabled(false) })
	var lookups atomic.Int32
	previous := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		lookups.Add(1)
		return nil, errors.New("no DNS in tests")
	}}
	t.Cleanup(func() { net.DefaultResolver = previous })

	for _, tc := range []struct {
		name       string
		setup      func() func()
		wantLookup bool
	}{
		{name: "local", setup: k8s.SetTestLocalMode, wantLookup: true},
		{name: "remote", setup: k8s.SetTestRemoteMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(tc.setup())
			lookups.Store(0)
			m := newTestManager(config.Config{})
			m.inCluster = func() bool { return false }
			svc := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Namespace: "argocd", Name: "argocd-server", Labels: map[string]string{"app.kubernetes.io/name": "argocd-server"}},
				Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 80}}},
			}
			_, _, err := m.discover(context.Background(), probeSnapshot{probeCluster: probeCluster{k8sClient: fake.NewSimpleClientset(svc)}})
			if !errors.Is(err, portforward.ErrAutoDisabled) {
				t.Fatalf("discover err = %v, want the port-forward-off error", err)
			}
			if got := lookups.Load() > 0; got != tc.wantLookup {
				t.Fatalf("Service name looked up = %t, want %t", got, tc.wantLookup)
			}
		})
	}
}
