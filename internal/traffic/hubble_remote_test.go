package traffic

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
)

// The relay's ClusterIP answers here, as a same-addressed relay on the
// cluster Radar's pod runs in would. Remote mode must not connect to it.
func TestConnectRemoteClusterSkipsDirectLane(t *testing.T) {
	t.Cleanup(k8s.SetTestRemoteMode())
	portforward.SetAutoDisabled(true)
	t.Cleanup(func() { portforward.SetAutoDisabled(false) })
	port := startStubRelay(t, nil)
	h := NewHubbleSource(fake.NewSimpleClientset(relayService(port, intstr.FromInt(4245))))
	h.relayNamespace = "kube-system"

	info, err := h.Connect(context.Background(), "test-ctx")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if info.Connected {
		t.Fatalf("remote mode connected to the relay's ClusterIP at %s", info.Address)
	}
	if !strings.Contains(info.Error, "only by port-forward") {
		t.Fatalf("error = %q, want the remote cluster explanation", info.Error)
	}

	h.mu.Lock()
	retryErr := h.tryDirectLocked(context.Background(), h.directAddressLocked("kube-system"))
	h.mu.Unlock()
	if !errors.Is(retryErr, errDirectNotAllowed) {
		t.Fatalf("direct retry = %v, want it refused", retryErr)
	}

	h.probeDirectAsync(h.directAddressLocked("kube-system"))
	if h.probedAddr != "" {
		t.Fatalf("background probe dialed %s in remote mode", h.probedAddr)
	}
}
