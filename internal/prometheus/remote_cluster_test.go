package prometheus

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

type countingTransport struct{ requests atomic.Int32 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.requests.Add(1)
	return nil, errors.New("unreachable")
}

// A Service address read from the remote cluster resolves on the network of
// the cluster Radar's pod runs in, where a same-named Prometheus would answer
// for the wrong cluster. Remote discovery must never send it a request.
func TestDiscoverDirectPassByMode(t *testing.T) {
	portforward.SetAutoDisabled(true)
	t.Cleanup(func() { portforward.SetAutoDisabled(false) })
	for _, tc := range []struct {
		name       string
		setup      func() func()
		wantDirect bool
	}{
		{name: "local", setup: k8s.SetTestLocalMode, wantDirect: true},
		{name: "remote", setup: k8s.SetTestRemoteMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(tc.setup())
			transport := &countingTransport{}
			c := &Client{
				httpClient: &http.Client{Timeout: time.Second, Transport: transport},
				k8sClient: fake.NewSimpleClientset(&corev1.Service{
					ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-server"},
					Spec:       corev1.ServiceSpec{ClusterIP: "10.0.0.50", Ports: []corev1.ServicePort{{Name: "http", Port: 9090}}},
				}),
				contextName: "target",
			}
			_, err := c.discover(context.Background(), c.discoveryGen)
			if !errors.Is(err, errAutoPortForwardDisabled) {
				t.Fatalf("err = %v, want the port-forward-off error after the direct pass", err)
			}
			if got := transport.requests.Load() > 0; got != tc.wantDirect {
				t.Fatalf("direct requests sent = %d, want direct pass %t", transport.requests.Load(), tc.wantDirect)
			}
		})
	}
}
